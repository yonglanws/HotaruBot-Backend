package config

import "testing"

func TestMockVerifierDeniesUnlessExplicitlyVerified(t *testing.T) {
	baseEnv(t)
	t.Setenv("OWNER_VERIFIER_MOCKS_UNUSED", "")
	t.Setenv("OWNER_VERIFIER_MODE", "mock")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OwnerVerifierMockVerified {
		t.Fatal("OWNER_VERIFIER_MODE=mock must deny by default unless OWNER_VERIFIER_MOCK_VERIFIED=1")
	}

	baseEnv(t)
	t.Setenv("OWNER_VERIFIER_MODE", "mock")
	t.Setenv("OWNER_VERIFIER_MOCK_VERIFIED", "1")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OwnerVerifierMockVerified {
		t.Fatal("explicit OWNER_VERIFIER_MOCK_VERIFIED=1 should opt in")
	}
}
