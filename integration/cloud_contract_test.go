package integration_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/cache"
	"hotarubot-backend/ournotes-cloud/internal/config"
	"hotarubot-backend/ournotes-cloud/internal/httpapi"
	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/ranking"
	"hotarubot-backend/ournotes-cloud/internal/secret"
	"hotarubot-backend/ournotes-cloud/internal/service"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

const pluginDirEnv = "BDON_CONTRACT_PLUGIN_DIR"

var contractGrant = model.SaveOwnerGrant{
	Subject:           model.SaveOwnerSubject{AppID: "contract-app", Platform: "bot:0123456789abcdef0123456789ab", Sender: "contract-user", Region: "tw", ProfileID: "20000000001"},
	DownloadAccountID: "51", ProofVersion: "contract-fixture-v1",
}

type contractVerifier struct{}

func (contractVerifier) VerifySaveOwner(_ context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	if subject != contractGrant.Subject {
		return model.SaveOwnerGrant{}, service.ErrProofRequired
	}
	return contractGrant, nil
}

type contractInput struct {
	CloudURL    string `json:"cloud_url"`
	DisabledURL string `json:"disabled_url"`
	APIKey      string `json:"api_key"`
	Now         int64  `json:"now"`
}

func TestPluginCloudContract(t *testing.T) {
	root := os.Getenv(pluginDirEnv)
	if root == "" {
		t.Skip("set " + pluginDirEnv + " to an absolute path to a trusted plugin checkout")
	}
	if !filepath.IsAbs(root) {
		t.Fatal(pluginDirEnv + " must be an absolute path")
	}
	if _, err := os.Stat(filepath.Join(root, "bdon", "cloud.py")); err != nil {
		t.Fatalf("locate the plugin CloudClient: %v", err)
	}
	python := os.Getenv("BDON_CONTRACT_PYTHON")
	if python == "" {
		python = "python3"
		if runtime.GOOS == "windows" {
			python = "python"
		}
	}
	python, err := exec.LookPath(python)
	if err != nil {
		t.Fatalf("find Python (override with BDON_CONTRACT_PYTHON): %v", err)
	}
	python, err = filepath.Abs(python)
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("plugin_contract.py")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("loopback", func(t *testing.T) {
		checkLoopbackContract(t, func(input *contractInput) {
			runContractPython(t, python, script, root, "http", input)
		})
	})
	t.Run("pytest", func(t *testing.T) {
		runContractPython(t, python, script, root, "pytest", nil)
	})
}

func runContractPython(t *testing.T, python, script, plugin, mode string, input *contractInput) {
	t.Helper()
	// The plugin pytest suite (including Chromium layout and round15 tests) takes
	// ~95-155s depending on runner and load; keep a generous budget so slow machines
	// do not get killed mid-render while normal runs still finish immediately.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-I", "-B", "-X", "utf8", script, mode, plugin)
	cmd.Dir = t.TempDir()
	// Keep only OS/runtime settings; never pass production config, proxy settings,
	// workstation credentials, or GitHub tokens to the external checkout.
	cmd.Env = []string{
		"HOME=" + cmd.Dir, "USERPROFILE=" + cmd.Dir,
		"TMPDIR=" + cmd.Dir, "TMP=" + cmd.Dir, "TEMP=" + cmd.Dir,
		"PYTEST_DISABLE_PLUGIN_AUTOLOAD=1",
	}
	for _, key := range []string{"PATH", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "LD_LIBRARY_PATH", "LOCALAPPDATA", "PLAYWRIGHT_BROWSERS_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	// Because HOME/USERPROFILE above point at an empty temp dir and -I ignores
	// PYTHONPATH env tweaks, Playwright otherwise looks for browsers under the
	// empty HOME and silently skips all 29 layout tests with a misleading
	// "Chromium is not installed" message. Point PLAYWRIGHT_BROWSERS_PATH at an
	// existing host browser cache when present (browser binaries only, no
	// credentials); if the host has none (CI without browsers), leave default
	// skip behavior unchanged.
	if _, ok := os.LookupEnv("PLAYWRIGHT_BROWSERS_PATH"); !ok {
		browserCache := ""
		if localAppData, ok := os.LookupEnv("LOCALAPPDATA"); ok && localAppData != "" && runtime.GOOS == "windows" {
			browserCache = filepath.Join(localAppData, "ms-playwright")
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			browserCache = filepath.Join(home, ".cache", "ms-playwright")
		}
		if info, err := os.Stat(browserCache); err == nil && info.IsDir() {
			cmd.Env = append(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH="+browserCache)
		}
	}
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(payload) // Keep even the synthetic bearer out of argv and the environment.
	}
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if input != nil {
		text = strings.ReplaceAll(text, input.APIKey, "[redacted]")
	}
	if err != nil {
		t.Fatalf("plugin %s: %v\n%s", mode, err, text)
	}
	t.Log(text)
}

// Only the game gateway and Open Platform are fixtures. Requests between Python,
// cloud, and ranking go through their real HTTP handlers over loopback.
func checkLoopbackContract(t *testing.T, check func(*contractInput)) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	now := time.Now().Unix()
	gatewayKey, openKey := rand.Text(), rand.Text()
	var saveReads, legacyReads atomic.Int32
	upstreamMux := http.NewServeMux()
	fixture := func(path, key string, serve http.HandlerFunc) {
		upstreamMux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+key {
				http.Error(w, "fixture auth failed", http.StatusUnauthorized)
				return
			}
			serve(w, r)
		})
	}
	fixture("/v1/tw/profile/20000000001", gatewayKey, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"playerProfile":{"id":"contract-player","name":"Contract Player","rankExp":321}}`)
	})
	fixture("/v1/tw/event/42/ranking/1,10,100", gatewayKey, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ranking":[{"rank":10,"point":60},{"rank":1,"point":120}]}`)
	})
	fixture("/v1/tw/event/42/ranking/1,10", gatewayKey, func(w http.ResponseWriter, _ *http.Request) {
		legacyReads.Add(1)
		_, _ = io.WriteString(w, `{"ranking":[{"rank":1,"point":125},{"rank":10,"point":65}]}`)
	})
	fixture("/saves/intl/"+contractGrant.DownloadAccountID, openKey, func(w http.ResponseWriter, _ *http.Request) {
		version := saveReads.Add(1)
		w.Header().Set("Content-Type", "application/gzip")
		gzipWriter := gzip.NewWriter(w)
		_, _ = fmt.Fprintf(gzipWriter, `{"_player":{"_profileId":%q,"_name":"Contract Player","_private":"fixture-internal-only","_memberCards":[{"_masterId":%d}],"_characters":[{"_masterId":1,"_exp":%d}]}}`, contractGrant.DownloadAccountID, 100+version, 1000*version)
		_ = gzipWriter.Close()
	})
	source := httptest.NewServer(upstreamMux)
	t.Cleanup(source.Close)
	gateway := upstream.NewGateway(source.URL, gatewayKey, 5, 1, 0)
	open := upstream.NewOpenPlatform(source.URL, openKey, 5, 1, 0)
	router := upstream.NewRouter("hybrid", gateway, open)

	rankingStore, err := ranking.Open(filepath.Join(dir, "ranking.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rankingStore.Close() })
	log := slog.New(slog.DiscardHandler)
	rankingConfig := ranking.Config{APIKey: rand.Text(), AdminKey: rand.Text()}
	rankHTTP := httptest.NewServer(ranking.NewServer(rankingStore, rankingConfig, log).Handler())
	t.Cleanup(rankHTTP.Close)

	// One older sample and one actual poll make a nonempty history and delta.
	if _, err := rankingStore.InsertSamples(ctx, []ranking.Sample{
		{Region: "tw", EventID: 42, Rank: 1, Score: 100, SampledAt: now - 3600, Source: "gateway"},
	}); err != nil {
		t.Fatal(err)
	}
	sampler := ranking.NewSampler(rankingStore, gateway, ranking.SamplerConfig{Tiers: []int{1, 10, 100}}, log)
	if err := sampler.SampleEvent(ctx, ranking.Event{Region: "tw", EventID: 42, EndAt: now + 7200}); err != nil {
		t.Fatal(err)
	}

	box, err := secret.New("", filepath.Join(dir, "save.key"))
	if err != nil {
		t.Fatal(err)
	}
	startCloud := func(db string, cfg config.Config, verifier service.SaveOwnerVerifier) string {
		st, err := store.Open(filepath.Join(dir, db))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		svc := service.NewWithSaveOwnerVerifier(cfg, st, cache.New(st), box, router, verifier)
		t.Cleanup(svc.Close)
		server := httptest.NewServer(httpapi.New(cfg, svc).Handler())
		t.Cleanup(server.Close)
		return server.URL
	}
	cfg := config.Config{APIKey: rand.Text(), UpstreamMode: "hybrid", OpenPlatformClientID: contractGrant.Subject.AppID}
	disabledURL := startCloud("disabled.db", cfg, nil)
	cfg.RankingBase, cfg.RankingAPIKey, cfg.RankingAdminKey = rankHTTP.URL, rankingConfig.APIKey, rankingConfig.AdminKey
	cloudURL := startCloud("cloud.db", cfg, contractVerifier{})

	check(&contractInput{CloudURL: cloudURL, DisabledURL: disabledURL, APIKey: cfg.APIKey, Now: now})

	if got := saveReads.Load(); got != 2 {
		t.Errorf("save fixture fetched %d times, want only explicit import and refresh", got)
	}
	if got := legacyReads.Load(); got != 1 {
		t.Errorf("snapshot fixture fetched %d times, want exactly one fallback", got)
	}
	events, err := rankingStore.ActiveEvents(ctx, now)
	if err != nil || len(events) != 1 || events[0].EventID != 42 {
		t.Errorf("only the enabled imported event should be eligible for polling: %+v (err: %v)", events, err)
	}
}
