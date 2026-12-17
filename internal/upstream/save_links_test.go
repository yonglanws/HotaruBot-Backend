package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestOpenPlatformSaveLinkProtocol(t *testing.T) {
	type requestBody map[string]any
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer app-secret" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		var body requestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		switch r.URL.Path {
		case "/save-links/start":
			if body["clientID"] != "app_1" || body["subject"] != "actor-hash" {
				t.Errorf("start request = %#v", body)
			}
			_, _ = io.WriteString(w, `{"ticket":"ticket-value","code":"007314","expiresIn":300}`)
		case "/save-links/status":
			if body["ticket"] != "ticket-value" {
				t.Errorf("status request = %#v", body)
			}
			_, _ = io.WriteString(w, `{"state":"approved","accounts":[{"saveServer":"intl","accountID":"21119987976"}]}`)
		case "/saves/verify-owner":
			if body["region"] != "tw" || body["profileId"] != "21119987976" {
				t.Errorf("verify request = %#v", body)
			}
			_, _ = io.WriteString(w, `{"verified":true,"downloadAccountId":"21119987976","proofVersion":"proof-1"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewRouter("gateway", nil, NewOpenPlatform(server.URL, "app-secret", 5, 2, 0))
	start, err := client.StartSaveLink(context.Background(), "app_1", "actor-hash")
	if err != nil {
		t.Fatal(err)
	}
	if start.Ticket != "ticket-value" || start.Code != "007314" || start.ExpiresIn != 300 {
		t.Fatalf("unexpected start response: %+v", start)
	}
	status, err := client.SaveLinkStatus(context.Background(), "app_1", "actor-hash", start.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "approved" || len(status.Accounts) != 1 || status.Accounts[0].AccountID != "21119987976" {
		t.Fatalf("unexpected status response: %+v", status)
	}
	proof, err := client.VerifySaveOwner(context.Background(), "app_1", "actor-hash", "tw", "21119987976")
	if err != nil {
		t.Fatal(err)
	}
	if !proof.Verified || proof.DownloadAccountID != "21119987976" || proof.ProofVersion != "proof-1" {
		t.Fatalf("unexpected owner response: %+v", proof)
	}
	want := []string{"POST /save-links/start", "POST /save-links/status", "POST /saves/verify-owner"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

func TestOpenPlatformSaveLinkPropagatesDeniedProof(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"not_found"}`)
	}))
	defer server.Close()

	client := NewOpenPlatform(server.URL, "app-secret", 5, 2, 0)
	_, err := client.VerifySaveOwner(context.Background(), "app_1", "actor-hash", "tw", "21119987976")
	upstreamErr, ok := err.(*Error)
	if !ok || upstreamErr.Status != http.StatusForbidden || upstreamErr.Code != "not_found" {
		t.Fatalf("verify error = %#v, want HTTP 403 not_found", err)
	}
}
