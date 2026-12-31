package app

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.design/x/clipboard"

	"github.com/rootlyhq/rootly-tui/internal/debug"
	"github.com/rootlyhq/rootly-tui/internal/oauth"
	"github.com/rootlyhq/rootly-tui/internal/observability"
)

const logsAccessTimeout = 10 * time.Second

// checkLogsAccess asks the API whether the user can read Observability logs.
func (m Model) checkLogsAccess() tea.Cmd {
	client := m.apiClient
	if client == nil {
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
	if msg.Client != m.apiClient {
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
	cmd := m.observability.Update(msg)
	if m.handleOAuthExpired(m.observability.Err()) {
		return m, m.setup.Init()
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
