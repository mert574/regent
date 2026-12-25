package telegram

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testToken = "123456:test-token"
	testUser  = 42
)

func writeConfig(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "telegram.toml")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig(writeConfig(t, "token = \"123456:test-token\"\nallowed_user_id = 42\n", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{Token: testToken, AllowedUserID: testUser}); cfg != want {
		t.Errorf("config = %+v, want %+v", cfg, want)
	}
}

func TestExampleFileLoads(t *testing.T) {
	// A checkout gives the file mode 644, so the test loads a copy.
	body, err := os.ReadFile("../../../telegram.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	// The user id in the file is 0, so a copy nobody filled in is refused.
	// That check comes last, so the rest of the file is right.
	_, err = LoadConfig(writeConfig(t, string(body), 0o600))
	if err == nil || !strings.Contains(err.Error(), "allowed_user_id is missing") {
		t.Errorf("error = %v, want only the user id refused", err)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		mode os.FileMode
		want string
	}{
		{"unknown key", "token = \"123456:test-token\"\nallowed_user_id = 42\nchat = 1", 0o600, "unknown key chat"},
		{"no token", "allowed_user_id = 42", 0o600, "token is missing"},
		{"no user id", `token = "123456:test-token"`, 0o600, "allowed_user_id is missing"},
		{"group can read it", "token = \"123456:test-token\"\nallowed_user_id = 42", 0o640, "chmod 600"},
		{"others can read it", "token = \"123456:test-token\"\nallowed_user_id = 42", 0o604, "chmod 600"},
		{"token has no quotes", "token = 123456:test-token\nallowed_user_id = 42", 0o600, "not valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, tt.body, tt.mode))
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not have %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "123456") {
				t.Errorf("error %q has a value of the file", err)
			}
		})
	}
}
