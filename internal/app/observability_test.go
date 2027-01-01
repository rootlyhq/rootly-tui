package app

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/rootlyhq/rootly-tui/internal/api"
	"github.com/rootlyhq/rootly-tui/internal/config"
	"github.com/rootlyhq/rootly-tui/internal/i18n"
	"github.com/rootlyhq/rootly-tui/internal/oauth"
	"github.com/rootlyhq/rootly-tui/internal/views"
)

// newLogsModel returns the app with a client of an API that grants access to logs or not.
func newLogsModel(t *testing.T, access *bool) Model {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	i18n.SetLanguage(i18n.LangEnglish)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/users/me" {
			fmt.Fprintf(w, `{"data":{"attributes":{"feature_flags":{"observability-logs":%t}}}}`, *access)
			return
		}
		fmt.Fprintf(w, `{"data":[{"id":"1","attributes":{"timestamp":%q,"service":"api","severity":"error","body":"payment failed"}}]}`,
			time.Now().Format(time.RFC3339))
	}))
	t.Cleanup(server.Close)
	if err := config.Save(&config.Config{APIKey: "key", Endpoint: server.URL, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	m := New("1.0.0")
	t.Cleanup(func() { _ = m.Close() })
	m.initialLoading = false
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 40})
	return update(m, m.checkLogsAccess()())
}

func update(m Model, msg tea.Msg) Model {
	next, _ := m.Update(msg)
	return next.(Model)
}

func pressKey(m Model, key string) (Model, tea.Cmd) {
	char, _ := utf8.DecodeRuneInString(key)
	msg := tea.KeyPressMsg{Text: key, Code: char}
	switch key {
	case "tab":
		msg = tea.KeyPressMsg{Code: tea.KeyTab}
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	case "ctrl+c":
		msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

func openLogs(t *testing.T, m Model) Model {
	t.Helper()
	m, _ = pressKey(m, "tab")
	m, load := pressKey(m, "tab")
	if m.activeTab != TabLogs || load == nil {
		t.Fatalf("tab %d", m.activeTab)
	}
	return update(m, load())
}

func screenText(m Model) string {
	return ansi.Strip(m.View().Content)
}

func TestLogsTab(t *testing.T) {
	access := true
	m := openLogs(t, newLogsModel(t, &access))
	for _, want := range []string{"LOGS", "payment failed", "● live", "pause"} {
		if !strings.Contains(screenText(m), want) {
			t.Errorf("screen does not show %q:\n%s", want, screenText(m))
		}
	}
	m, _ = pressKey(m, "l")
	if m.logs.Visible || !strings.Contains(screenText(m), "severity:error") {
		t.Error("l did not filter by level")
	}
	m, _ = pressKey(m, "?")
	if !strings.Contains(screenText(m), "Count by service") {
		t.Error("help does not list the keys of the logs tab")
	}
	if height := lipgloss.Height(m.View().Content); height > 40 {
		t.Errorf("help is %d lines high", height)
	}
	m, _ = pressKey(m, "?")
	m, _ = pressKey(m, "tab")
	if m.activeTab != TabIncidents {
		t.Errorf("tab %d", m.activeTab)
	}
}

func TestLogsTabKeepsTypedKeys(t *testing.T) {
	access := true
	m := openLogs(t, newLogsModel(t, &access))
	m, _ = pressKey(m, "/")
	for _, key := range []string{"q", "?", "A", "tab"} {
		m, _ = pressKey(m, key)
	}
	if !m.editingLogs() || m.help.Visible || m.about.Visible || !strings.Contains(screenText(m), "› q?A") {
		t.Errorf("keys left the editor:\n%s", screenText(m))
	}
	m = update(m, tea.PasteMsg{Content: "pasted"})
	if !strings.Contains(screenText(m), "› q?Apasted") {
		t.Error("paste did not reach the editor")
	}
	if _, cmd := pressKey(m, "ctrl+c"); cmd == nil {
		t.Error("ctrl+c does not quit")
	}
	m, cmd := pressKey(m, "esc")
	if m.editingLogs() || cmd != nil {
		t.Error("esc did not close the editor")
	}
}

func TestLogsTabFitsTheTerminal(t *testing.T) {
	access := true
	m := openLogs(t, newLogsModel(t, &access))
	for _, language := range i18n.SupportedLanguages {
		i18n.SetLanguage(language)
		for _, size := range [][2]int{{80, 24}, {120, 40}, {200, 60}} {
			m = update(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			if height := lipgloss.Height(m.View().Content); height > size[1] {
				t.Errorf("%s: %d lines in a terminal of %v", language, height, size)
			}
		}
	}
	i18n.SetLanguage(i18n.LangEnglish)
}

func TestLogsTabFollowsAccess(t *testing.T) {
	access := false
	m := newLogsModel(t, &access)
	if m.observability != nil || strings.Contains(screenText(m), "LOGS") {
		t.Fatal("shows the logs tab without access")
	}
	access = true
	granted := m.checkLogsAccess()()
	m = update(m, LogsAccessMsg{Client: &api.Client{}, Available: true})
	if m.observability != nil {
		t.Error("used the answer for another login")
	}
	m = openLogs(t, update(m, granted))
	view := m.observability
	m = update(m, LogsAccessMsg{Client: m.apiClient, Err: errors.New("offline")})
	m = update(m, granted)
	if m.observability != view {
		t.Error("lost the logs that were loaded")
	}
	m = update(m, LogsAccessMsg{Client: m.apiClient})
	if m.observability != nil || m.activeTab != TabIncidents {
		t.Error("kept the logs tab without access")
	}
}

func TestLogsTabEndsWithTheLogin(t *testing.T) {
	access := true
	m := openLogs(t, newLogsModel(t, &access))
	m.handleOAuthExpired(fmt.Errorf("request failed: %w", oauth.ErrTokenRefreshFailed))
	if m.observability != nil || m.screen != ScreenSetup {
		t.Error("kept the logs of an expired login")
	}
	m = update(m, views.ConnectionSavedMsg{Success: true})
	if m.observability != nil {
		t.Error("shows logs before the new login was checked")
	}
	m = update(m, m.checkLogsAccess()())
	m = update(m, views.PreferencesSavedMsg{Success: true})
	if m.observability == nil {
		t.Error("the new login has no logs tab")
	}
}

func TestLogoutRemovesTheLogsTab(t *testing.T) {
	access := true
	m := openLogs(t, newLogsModel(t, &access))
	pending := m.checkLogsAccess()()
	m = update(m, views.OAuthLogoutResultMsg{Error: "offline"})
	if m.observability == nil {
		t.Fatal("a failed logout removed the logs tab")
	}
	m = update(m, views.OAuthLogoutResultMsg{Success: true})
	m = update(m, pending)
	if m.observability != nil || m.activeTab != TabIncidents {
		t.Error("kept the logs after the logout")
	}
	if m.checkLogsAccess() != nil {
		t.Error("checked access without a login")
	}
	m = update(m, views.ConnectionSavedMsg{Success: true})
	if m = update(m, m.checkLogsAccess()()); m.observability == nil {
		t.Error("the new login has no logs tab")
	}
}

func TestRefreshRemovesTheLogsTabWithoutAccess(t *testing.T) {
	access := true
	m := openLogs(t, newLogsModel(t, &access))
	access = false
	m, cmd := pressKey(m, "r")
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("refresh did not check access")
	}
	for _, next := range batch {
		if msg, ok := next().(LogsAccessMsg); ok {
			m = update(m, msg)
		}
	}
	if m.observability != nil || m.activeTab != TabIncidents {
		t.Error("kept the logs tab without access")
	}
}
