package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInsideRoot(t *testing.T) {
	root := t.TempDir()
	out := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(out, "secret"), []byte("x"), 0o644)
	os.Symlink(filepath.Join(out, "secret"), filepath.Join(root, "link"))
	if _, err := insideRoot(root, "a.txt"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../" + filepath.Base(out) + "/secret", filepath.Join(out, "secret"), "link"} {
		if _, err := insideRoot(root, p); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}

func TestUploadToolNeedsWriteAndProject(t *testing.T) {
	home, _ := os.UserHomeDir()
	for _, c := range []struct {
		root  string
		write bool
	}{{t.TempDir(), false}, {home, true}, {"", true}} {
		for _, tool := range smsFileTools(c.root, c.write) {
			if tool.Name == "wrapi_upload" {
				t.Errorf("upload offered for root=%q write=%v", c.root, c.write)
			}
		}
	}
	if n := len(smsFileTools(t.TempDir(), true)); n != 3 {
		t.Errorf("tools = %d, want 3", n)
	}
}

func TestUploadableRefusesSecrets(t *testing.T) {
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	for _, rel := range []string{".env", "sub/.git/config", "certs/server.pem", "my-secrets.txt", "id_ed25519", "api_token.json"} {
		if err := uploadable(root, filepath.Join(root, rel)); err == nil {
			t.Errorf("%s allowed", rel)
		}
	}
	for _, rel := range []string{"notes.txt", "build/out.zip", "README.md"} {
		if err := uploadable(root, filepath.Join(root, rel)); err != nil {
			t.Errorf("%s refused: %v", rel, err)
		}
	}
}
