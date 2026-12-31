// Package observability is the tab with live Observability logs, their patterns and their counts.
package observability

import (
	"context"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/rootlyhq/rootly-tui/internal/api"
	"github.com/rootlyhq/rootly-tui/internal/logquery"
	"github.com/rootlyhq/rootly-tui/internal/logtail"
)

const (
	summaryInterval  = 30 * time.Second
	patternsPageSize = 25
	countsPageSize   = 50
	defaultRange     = 15 * time.Minute
	bufferSize       = 2000
	wheelRows        = 3
	webMargin        = 5 * time.Second
)

// Client loads the data that the view shows.
type Client interface {
	logtail.Fetcher
	ListLogPatterns(ctx context.Context, query api.LogPatternsQuery) (*api.LogPatternsResult, error)
	CountLogs(ctx context.Context, query api.LogCountsQuery) (*api.LogCountsResult, error)
}

// Options configures the view.
type Options struct {
	Client      Client
	WebURL      string
	Location    *time.Location
	OpenBrowser func(url string) error
	// Copy puts text on the clipboard.
	Copy func(text string) error
}

type section int

const (
	logsSection section = iota
	patternsSection
	countsSection
	sectionCount
)

type editor int

const (
	noEditor editor = iota
	queryEditor
	filterEditor
	lastFilterEditor
	nameEditor
)

// feed tracks the polling of one section.
type feed struct {
	interval  time.Duration
	timer     int64
	loading   bool
	stopped   bool
	failures  int
	err       error
	updatedAt time.Time
}

type logsMsg struct {
	generation int64
	batch      logtail.Batch
	err        error
}

type patternsMsg struct {
	generation int64
	result     *api.LogPatternsResult
	err        error
}

type countsMsg struct {
	generation int64
	field      string
	result     *api.LogCountsResult
	err        error
}

type timerMsg struct {
	section section
	timer   int64
}

// lastID numbers requests and timers. All views share it, so that a message meant for a
// view of an earlier login never matches one in the current view.
var lastID atomic.Int64

// Model is the Bubble Tea model of the view.
type Model struct {
	options Options
	visible bool

	generation int64
	fetchCtx   context.Context
	cancel     context.CancelFunc
	poller     *logtail.Poller
	feeds      [sectionCount]feed

	section       section
	query         string
	matches       *regexp.Regexp
	since         time.Duration
	width, height int

	entries  []api.LogEntry
	pending  []api.LogEntry
	selected int
	offset   int
	unseen   int
	paused   bool
	missed   bool
	older    older

	patterns        []api.LogPattern
	ignoredFilters  string
	selectedPattern int
	patternOffset   int

	counts        []api.LogCount
	countTotal    int64
	countField    string
	selectedCount int
	countOffset   int

	wrap         bool
	details      bool
	detailScroll int
	notice       string

	editor     editor
	input      textinput.Model
	savedNames []string
}

// New creates a hidden view. It loads nothing until Show.
func New(options Options) *Model {
	input := textinput.New()
	input.Prompt = "› "
	m := &Model{options: options, input: input, since: defaultRange, countField: countFields[0], width: 80, height: 24}
	m.feeds[logsSection].interval = logtail.DefaultInterval
	m.feeds[patternsSection].interval = summaryInterval
	m.feeds[countsSection].interval = summaryInterval
	m.reset("")
	return m
}

// Show starts polling, or resumes it where Hide left off.
func (m *Model) Show() tea.Cmd {
	m.visible = true
	return m.showSection(m.section)
}

// Hide stops polling until the next Show.
func (m *Model) Hide() {
	m.visible = false
	m.closeEditor()
}

// Close cancels the running requests. The view must not be used afterwards.
func (m *Model) Close() {
	m.visible = false
	m.cancel()
}

// Editing reports whether the user is typing, so that every key belongs to the view.
func (m *Model) Editing() bool {
	return m.editor != noEditor
}

// Err returns the error of the last request of the current section, if it failed.
func (m *Model) Err() error {
	return m.feeds[m.section].err
}

// SetSize sets the space that View fills.
func (m *Model) SetSize(width, height int) {
	m.width, m.height = width, height
	m.input.SetWidth(max(width-8, 1))
	m.scrollToSelection()
}

// SetLocation sets the timezone of the displayed times.
func (m *Model) SetLocation(location *time.Location) {
	m.options.Location = location
}

// Update handles one message.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	cmd := m.handle(msg)
	m.scrollToSelection()
	return cmd
}

func (m *Model) handle(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case logsMsg:
		if msg.generation != m.generation {
			return nil
		}
		if msg.err == nil {
			m.addEntries(msg.batch)
		}
		return m.finish(logsSection, msg.err)
	case patternsMsg:
		if msg.generation != m.generation {
			return nil
		}
		if msg.err == nil {
			m.setPatterns(msg.result)
		}
		return m.finish(patternsSection, msg.err)
	case countsMsg:
		if msg.generation != m.generation {
			return nil
		}
		if msg.field != m.countField {
			m.feeds[countsSection].loading = false
			return m.schedule(countsSection, 0)
		}
		if msg.err == nil {
			m.setCounts(msg.result)
		}
		return m.finish(countsSection, msg.err)
	case olderMsg:
		m.addOlder(msg)
	case timerMsg:
		if m.visible && msg.section == m.section && msg.timer == m.feeds[msg.section].timer {
			return m.fetch(msg.section)
		}
	case tea.MouseWheelMsg:
		m.scrollWheel(msg)
	case tea.KeyPressMsg:
		m.notice = ""
		if m.editor != noEditor {
			return m.handleEditorKey(msg)
		}
		return m.handleKey(msg)
	default:
		if m.editor != noEditor {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return cmd
		}
	}
	return nil
}

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	switch key := msg.String(); key {
	case "v":
		return m.showSection((m.section + 1) % sectionCount)
	case "V":
		return m.showSection((m.section + sectionCount - 1) % sectionCount)
	case "[", "]":
		return m.changeRange(key == "]")
	case "s", "S":
		return m.filterBySelection("service", key == "S")
	case "l", "L":
		return m.filterBySelection("severity", key == "L")
	case "t", "T":
		return m.filterBySelection("trace_id", key == "T")
	case "y", "Y", "u":
		m.copySelection(key)
	case "b":
		return m.nextCountField()
	case "space":
		if m.section == logsSection {
			m.togglePause()
		}
	case "/":
		return m.edit(queryEditor, m.query)
	case "f":
		return m.edit(filterEditor, "")
	case "e":
		_, last := logquery.SplitLast(m.query)
		return m.edit(lastFilterEditor, last)
	case "x":
		rest, _ := logquery.SplitLast(m.query)
		return m.setQuery(rest)
	case "c":
		return m.setQuery("")
	case "a":
		if m.query == "" {
			m.notice = text("notice.nothing_to_save")
			return nil
		}
		return m.edit(nameEditor, "")
	case "r":
		return m.refresh()
	case "j", "down":
		return m.moveDown(1)
	case "k", "up":
		m.moveSelection(-1)
	case "pgdown", "ctrl+d":
		return m.moveDown(m.pageStep())
	case "pgup", "ctrl+u":
		m.moveSelection(-m.pageStep())
	case "g", "home":
		m.moveSelection(-m.rowCount())
	case "G", "end":
		return m.moveDown(m.rowCount())
	case "J":
		m.detailScroll++
	case "K":
		m.detailScroll = max(m.detailScroll-1, 0)
	case "enter":
		if m.section == countsSection {
			return m.showCountedLogs()
		}
		m.details = !m.details
		m.detailScroll = 0
	case "esc":
		m.details = false
	case "w":
		m.wrap = !m.wrap
	case "d":
		return m.showPatternLogs()
	case "o":
		m.openInBrowser()
	}
	return nil
}

func (m *Model) handleEditorKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		m.closeEditor()
		return nil
	case "enter":
		if m.editor == nameEditor {
			m.saveQuery(strings.TrimPrefix(strings.TrimSpace(m.input.Value()), "@"))
			return nil
		}
		value, err := logquery.Expand(m.input.Value())
		if err != nil {
			m.notice = err.Error()
			return nil
		}
		switch m.editor {
		case filterEditor:
			value = strings.TrimSpace(m.query + " " + value)
		case lastFilterEditor:
			rest, _ := logquery.SplitLast(m.query)
			value = strings.TrimSpace(rest + " " + value)
		}
		m.closeEditor()
		return m.setQuery(value)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return cmd
}

func (m *Model) edit(kind editor, value string) tea.Cmd {
	m.editor = kind
	m.savedNames = nil
	switch kind {
	case queryEditor:
		m.input.Placeholder = `service:gateway severity:(error OR fatal) "connection refused"`
	case nameEditor:
		m.input.Placeholder = "gateway-errors"
	default:
		m.input.Placeholder = "severity:error, -service:cron or @http.status_code:502"
	}
	if kind != nameEditor {
		saved, err := logquery.Saved()
		if err != nil {
			m.notice = err.Error()
		}
		m.savedNames = slices.Sorted(maps.Keys(saved))
	}
	m.input.SetValue(value)
	m.input.CursorEnd()
	return m.input.Focus()
}

func (m *Model) closeEditor() {
	m.editor = noEditor
	m.input.Blur()
}

func (m *Model) saveQuery(name string) {
	if err := logquery.Save(name, m.query); err != nil {
		m.notice = err.Error()
		return
	}
	m.closeEditor()
	m.notice = textf("notice.saved_query", "Name", name)
}

// reset drops everything loaded for the previous query.
func (m *Model) reset(query string) {
	if m.cancel != nil {
		m.cancel()
	}
	m.generation = lastID.Add(1)
	m.fetchCtx, m.cancel = context.WithCancel(context.Background())
	m.query = query
	m.matches = matcher(query)
	m.poller = logtail.NewPoller(m.options.Client, query, m.since, logtail.DefaultInterval)
	for i := range m.feeds {
		m.feeds[i] = feed{interval: m.feeds[i].interval, timer: lastID.Add(1)}
	}
	m.entries, m.pending, m.patterns, m.counts = nil, nil, nil, nil
	m.older = older{token: lastID.Add(1)}
	m.selected, m.offset, m.unseen = 0, 0, 0
	m.selectedPattern, m.patternOffset, m.detailScroll = 0, 0, 0
	m.selectedCount, m.countOffset = 0, 0
	m.paused, m.missed = false, false
	m.ignoredFilters = ""
}

func (m *Model) setQuery(query string) tea.Cmd {
	if query == m.query {
		return nil
	}
	m.reset(query)
	return m.fetch(m.section)
}

func (m *Model) showSection(next section) tea.Cmd {
	m.section = next
	m.detailScroll = 0
	current := &m.feeds[next]
	if current.loading || current.stopped {
		return nil
	}
	return m.schedule(next, current.interval-time.Since(current.updatedAt))
}

func (m *Model) refresh() tea.Cmd {
	if m.feeds[m.section].loading {
		return nil
	}
	m.feeds[m.section].stopped = false
	return m.fetch(m.section)
}

func (m *Model) fetch(target section) tea.Cmd {
	current := &m.feeds[target]
	if current.loading {
		return nil
	}
	current.loading = true
	current.timer = lastID.Add(1)
	ctx, generation := m.fetchCtx, m.generation
	if target == countsSection {
		return m.fetchCounts(ctx)
	}
	if target == patternsSection {
		client := m.options.Client
		query := api.LogPatternsQuery{Query: m.query, From: m.windowStart(), PageSize: patternsPageSize}
		return func() tea.Msg {
			result, err := client.ListLogPatterns(ctx, query)
			return patternsMsg{generation: generation, result: result, err: err}
		}
	}
	poller := m.poller
	return func() tea.Msg {
		batch, err := poller.Poll(ctx)
		return logsMsg{generation: generation, batch: batch, err: err}
	}
}

// finish records the outcome of a fetch and schedules the next one.
func (m *Model) finish(target section, err error) tea.Cmd {
	current := &m.feeds[target]
	current.loading = false
	current.updatedAt = time.Now()
	current.err = err
	if err == nil {
		current.failures = 0
		return m.schedule(target, current.interval)
	}
	current.failures++
	if !logtail.Retryable(err) {
		current.stopped = true
		return nil
	}
	return m.schedule(target, logtail.RetryDelay(err, current.interval, current.failures))
}

func (m *Model) schedule(target section, delay time.Duration) tea.Cmd {
	if !m.visible {
		return nil
	}
	if delay <= 0 {
		return m.fetch(target)
	}
	m.feeds[target].timer = lastID.Add(1)
	msg := timerMsg{section: target, timer: m.feeds[target].timer}
	return tea.Tick(delay, func(time.Time) tea.Msg { return msg })
}

func (m *Model) addEntries(batch logtail.Batch) {
	m.missed = batch.Missed
	if m.paused {
		m.pending = m.merge(m.pending, batch.Entries)
		return
	}
	m.show(batch.Entries)
}

// show adds new logs to the list. A reader at the top follows them.
func (m *Model) show(entries []api.LogEntry) {
	following := m.selected == 0
	added := m.insert(entries)
	if following {
		m.selected, m.offset = 0, 0
		return
	}
	m.unseen += added
}

// insert adds the logs that are not in the list yet, without moving the selected one.
func (m *Model) insert(entries []api.LogEntry) int {
	known := make(map[string]bool, len(m.entries))
	for _, entry := range m.entries {
		known[entry.ID] = true
	}
	fresh := slices.DeleteFunc(slices.Clone(entries), func(e api.LogEntry) bool { return known[e.ID] })
	if len(fresh) == 0 {
		return 0
	}
	selectedID := ""
	if len(m.entries) > 0 {
		selectedID = m.entries[m.selected].ID
	}
	if len(m.entries)+len(fresh) > bufferSize {
		// The oldest logs are about to go, so older ones must load from a new position.
		m.older = older{token: lastID.Add(1)}
	}
	m.entries = m.merge(m.entries, fresh)
	previous := m.selected
	if index := slices.IndexFunc(m.entries, func(e api.LogEntry) bool { return e.ID == selectedID }); index >= 0 {
		m.selected = index
	} else if selectedID != "" {
		m.selected = len(m.entries) - 1
	}
	m.offset = max(m.offset+m.selected-previous, 0)
	return len(fresh)
}

func (m *Model) merge(existing, added []api.LogEntry) []api.LogEntry {
	merged := slices.Concat(added, existing)
	slices.SortStableFunc(merged, func(a, b api.LogEntry) int { return b.Timestamp.Compare(a.Timestamp) })
	return merged[:min(len(merged), bufferSize)]
}

func (m *Model) togglePause() {
	m.paused = !m.paused
	if !m.paused {
		m.show(m.pending)
		m.pending = nil
	}
}

func (m *Model) setPatterns(result *api.LogPatternsResult) {
	selectedID := ""
	if m.selectedPattern < len(m.patterns) {
		selectedID = m.patterns[m.selectedPattern].ID
	}
	m.patterns = result.Patterns
	m.ignoredFilters = result.IgnoredFilters
	index := slices.IndexFunc(m.patterns, func(p api.LogPattern) bool { return p.ID == selectedID })
	if index < 0 {
		index = max(min(m.selectedPattern, len(m.patterns)-1), 0)
	}
	m.selectedPattern = index
}

func (m *Model) rowCount() int {
	switch m.section {
	case patternsSection:
		return len(m.patterns)
	case countsSection:
		return len(m.counts)
	default:
		return len(m.entries)
	}
}

// position returns the selected row and the first visible row of the current section.
func (m *Model) position() (selected, offset *int) {
	switch m.section {
	case patternsSection:
		return &m.selectedPattern, &m.patternOffset
	case countsSection:
		return &m.selectedCount, &m.countOffset
	default:
		return &m.selected, &m.offset
	}
}

// moveDown moves the selection down, and loads older logs when it is already on the last one.
func (m *Model) moveDown(delta int) tea.Cmd {
	if m.section == logsSection && m.selected >= len(m.entries)-1 {
		return m.loadOlder()
	}
	m.moveSelection(delta)
	return nil
}

func (m *Model) moveSelection(delta int) {
	target, _ := m.position()
	*target = max(min(*target+delta, m.rowCount()-1), 0)
	m.detailScroll = 0
	if m.section == logsSection && m.selected == 0 {
		m.unseen = 0
	}
}

func (m *Model) showPatternLogs() tea.Cmd {
	if m.section != patternsSection || m.selectedPattern >= len(m.patterns) {
		return nil
	}
	query := m.patterns[m.selectedPattern].LogsQuery
	if query == "" {
		m.notice = text("notice.no_query")
		return nil
	}
	m.section = logsSection
	m.details = false
	if query == m.query {
		return m.showSection(logsSection)
	}
	return m.setQuery(query)
}

// scrollWheel scrolls the details when they cover the list, and moves the selection otherwise.
func (m *Model) scrollWheel(msg tea.MouseWheelMsg) {
	delta := wheelRows
	switch msg.Button {
	case tea.MouseWheelUp:
		delta = -wheelRows
	case tea.MouseWheelDown:
	default:
		return
	}
	if list, _ := m.columns(); list == 0 {
		m.detailScroll = max(m.detailScroll+delta, 0)
		return
	}
	m.moveSelection(delta)
}

func (m *Model) openInBrowser() {
	if err := m.options.OpenBrowser(m.webURL(time.Now())); err != nil {
		m.notice = textf("notice.browser_error", "Error", err)
	}
}

// webURL links to the current section in Rootly, around the selected log if there is one.
func (m *Model) webURL(now time.Time) string {
	params := url.Values{}
	if m.query != "" {
		params.Set("q", m.query)
	}
	page := "logs"
	if m.section == patternsSection {
		page = "patterns"
	}
	if m.section == logsSection && m.selected < len(m.entries) {
		// A log's own page shows its details.
		page += "/" + url.PathEscape(m.entries[m.selected].ID)
		at := m.entries[m.selected].Timestamp
		to := at.Add(webMargin)
		if limit := now.Add(-time.Second); to.After(limit) && limit.After(at) {
			to = limit
		}
		params.Set("range", "custom")
		params.Set("from", at.Add(-webMargin).UTC().Format(time.RFC3339Nano))
		params.Set("to", to.UTC().Format(time.RFC3339Nano))
	} else {
		params.Set("range", timeRanges[m.rangeIndex()].label)
	}
	return strings.TrimSuffix(m.options.WebURL, "/") + "/account/observability/" + page + "?" + params.Encode()
}

// matcher finds the words that a query searches for, or is nil when there are none.
func matcher(query string) *regexp.Regexp {
	terms := logquery.Text(query)
	if len(terms) == 0 {
		return nil
	}
	for i, term := range terms {
		terms[i] = regexp.QuoteMeta(term)
	}
	return regexp.MustCompile("(?i)" + strings.Join(terms, "|"))
}
