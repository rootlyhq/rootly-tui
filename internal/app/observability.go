package app

import (
	"context"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"golang.design/x/clipboard"

	"github.com/rootlyhq/rootly-tui/internal/api"
	"github.com/rootlyhq/rootly-tui/internal/debug"
	"github.com/rootlyhq/rootly-tui/internal/oauth"
	"github.com/rootlyhq/rootly-tui/internal/observability"
)

const logsAccessTimeout = 10 * time.Second

// checkLogsAccess asks the API whether the user can read Observability logs.
func (m Model) checkLogsAccess() tea.Cmd {
	client := m.apiClient
	if client == nil || m.loginEnded {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), logsAccessTimeout)
		defer cancel()
		available, err := client.LogsAvailable(ctx)
		return LogsAccessMsg{Client: client, Available: available, Err: err}
	}
}

// handleLogsAccess shows or removes the logs tab. An unclear answer changes nothing.
func (m *Model) handleLogsAccess(msg LogsAccessMsg) {
	if msg.Client != m.apiClient || m.loginEnded {
		return
	}
	if msg.Err != nil {
		debug.Logger.Warn("Could not check access to Observability logs", "error", msg.Err)
		return
	}
	if !msg.Available {
		m.closeObservability()
		return
	}
	if m.observability != nil {
		return
	}
	m.observability = observability.New(observability.Options{
		Client:      m.apiClient,
		WebURL:      oauth.DeriveAuthBaseURL(m.cfg.Endpoint),
		Location:    m.cfg.GetLocation(),
		OpenBrowser: m.urlOpener,
		Copy:        copyToClipboard,
	})
	m.observability.SetSize(m.width-4, m.height-10)
}

// endLogin removes the logs of a login that ended and ignores access checks that
// are still running for it.
func (m *Model) endLogin() {
	m.loginEnded = true
	m.closeObservability()
}

// startLogin uses a client for a new login, whose access to logs is not known yet.
func (m *Model) startLogin(client *api.Client) {
	m.closeObservability()
	m.apiClient = client
	m.loginEnded = false
}

func (m *Model) closeObservability() {
	if m.observability == nil {
		return
	}
	m.observability.Close()
	m.observability = nil
	if m.activeTab == TabLogs {
		m.activeTab = TabIncidents
	}
}

func (m Model) editingLogs() bool {
	return m.screen == ScreenMain && m.activeTab == TabLogs && m.observability.Editing()
}

func (m Model) updateObservability(msg tea.Msg) (tea.Model, tea.Cmd) {
	refresh := false
	if press, ok := msg.(tea.KeyPressMsg); ok {
		refresh = key.Matches(press, m.keys.Refresh) && !m.observability.Editing()
	}
	cmd := m.observability.Update(msg)
	if m.handleOAuthExpired(m.observability.Err()) {
		return m, m.setup.Init()
	}
	if refresh {
		// The user may have lost access, which removes the tab.
		cmd = tea.Batch(cmd, m.checkLogsAccess())
	}
	return m, cmd
}

func copyToClipboard(text string) error {
	if err := clipboard.Init(); err != nil {
		debug.Logger.Error("Failed to initialize clipboard", "error", err)
		return err
	}
	_, err := clipboard.Write(context.Background(), clipboard.FmtText, []byte(text))
	return err
}
