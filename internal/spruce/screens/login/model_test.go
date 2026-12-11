package login

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Thelost77/pine/internal/spruce/jellyfin"
	"github.com/Thelost77/pine/internal/ui"
	tea "github.com/charmbracelet/bubbletea"
)

func TestLoginModel_UpdateAndLoginCmd(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := jellyfin.AuthResponse{
			User:        jellyfin.User{ID: "usr-1", Name: "bob"},
			AccessToken: "tok-1",
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	m := New(ui.DefaultStyles())
	if m.Focused() != fieldServer {
		t.Errorf("expected focus on fieldServer, got %d", m.Focused())
	}

	// Type server URL
	m.inputs[fieldServer].SetValue(server.URL)
	m.inputs[fieldUsername].SetValue("bob")
	m.inputs[fieldPassword].SetValue("pass")

	// Tab to password
	m.focused = fieldPassword

	// Trigger enter on password field
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected non-nil cmd on submit")
	}

	msg := cmd()
	success, ok := msg.(LoginSuccessMsg)
	if !ok {
		t.Fatalf("expected LoginSuccessMsg, got %T: %+v", msg, msg)
	}
	if success.Token != "tok-1" || success.UserID != "usr-1" {
		t.Errorf("unexpected success msg: %+v", success)
	}

	// Test View rendering
	v := m.View()
	if v == "" {
		t.Error("expected non-empty view")
	}
}

// TestLoginUsesFallbackURL verifies that a login reaches the server through a
// fallback address when the connection to the server address does not open,
// and that a fallback address with no scheme gets http://.
func TestLoginUsesFallbackURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jellyfin.AuthResponse{User: jellyfin.User{ID: "usr-1"}, AccessToken: "tok-1"})
	}))
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedURL := "http://" + listener.Addr().String()
	_ = listener.Close()

	m := New(ui.DefaultStyles())
	m.inputs[fieldServer].SetValue(closedURL)
	m.inputs[fieldFallbacks].SetValue(" " + strings.TrimPrefix(server.URL, "http://") + " , ")
	m.inputs[fieldUsername].SetValue("bob")
	m.inputs[fieldPassword].SetValue("pass")
	m.focused = fieldPassword

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	msg := cmd()
	success, ok := msg.(LoginSuccessMsg)
	if !ok {
		t.Fatalf("expected LoginSuccessMsg, got %T: %+v", msg, msg)
	}
	if want := []string{server.URL}; !slices.Equal(success.FallbackURLs, want) {
		t.Errorf("fallback URLs = %q, want %q", success.FallbackURLs, want)
	}
}

func TestPrefillShowsSavedValues(t *testing.T) {
	m := New(ui.DefaultStyles())
	m.Prefill("http://jellyfin.example.ts.net:8096", []string{"http://192.168.1.10:8096"}, "bob")

	if got := m.ServerURL(); got != "http://jellyfin.example.ts.net:8096" {
		t.Errorf("server = %q", got)
	}
	if got := m.FallbackURLs(); got != "http://192.168.1.10:8096" {
		t.Errorf("fallback URLs = %q", got)
	}
	if got := m.Username(); got != "bob" {
		t.Errorf("username = %q", got)
	}
	if got := m.Password(); got != "" {
		t.Errorf("password = %q, want empty", got)
	}
}
