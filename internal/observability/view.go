package observability

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/rootlyhq/rootly-tui/internal/api"
	"github.com/rootlyhq/rootly-tui/internal/i18n"
	"github.com/rootlyhq/rootly-tui/internal/styles"
	"github.com/rootlyhq/rootly-tui/internal/termtext"
)

const (
	minWidth, minHeight = 50, 10
	splitWidth          = 110
	maxWrappedLines     = 3
	editorHeight        = 3
	maxBarWidth         = 30
	timeLayout          = "15:04:05.000"
)

var (
	plainStyle    = lipgloss.NewStyle()
	boldStyle     = lipgloss.NewStyle().Bold(true)
	mutedStyle    = styles.TextDim
	accentStyle   = lipgloss.NewStyle().Foreground(styles.ColorHighlight)
	matchStyle    = lipgloss.NewStyle().Background(styles.ColorWarning).Foreground(styles.ColorBackground)
	selectedStyle = lipgloss.NewStyle().Background(lipgloss.Color("#312E58"))
)

type column struct {
	title string
	width int
}

type cell struct {
	text  string
	style lipgloss.Style
	// searchable marks text in which the words of the query stand out.
	searchable bool
}

// text and textf return translations. The arguments of textf are pairs of names and values.
func text(id string) string {
	return i18n.T("observability." + id)
}

func textf(id string, pairs ...any) string {
	data := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		data[fmt.Sprint(pairs[i])] = pairs[i+1]
	}
	return i18n.Tf("observability."+id, data)
}

func (m *Model) format(t time.Time, layout string) string {
	return t.In(m.options.Location).Format(layout)
}

// View renders the tab in the space given to SetSize.
func (m *Model) View() string {
	if m.width < minWidth || m.height < minHeight {
		return ansi.Truncate(text("too_small"), max(m.width, 0), "…")
	}
	lines := []string{m.headerLine(), m.queryLine()}
	lines = append(lines, m.body()...)
	lines = append(lines, m.noticeLine())
	lines = append(lines, m.footer()...)
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, m.width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m *Model) bodyHeight() int {
	height := m.height - 3
	if m.editor != noEditor {
		height -= editorHeight
	}
	return height
}

func (m *Model) headerLine() string {
	left := ""
	for i, title := range []string{text("section.logs"), text("section.patterns"), text("section.counts")} {
		style := mutedStyle
		if section(i) == m.section {
			style = accentStyle.Bold(true).Underline(true)
		}
		left += style.Render(title) + "  "
	}
	left += " " + m.stateLabel()

	current := m.feeds[m.section]
	right := textf("rows", "Count", m.rowCount())
	if !current.updatedAt.IsZero() {
		right += " · " + textf("updated", "Time", m.format(current.updatedAt, "15:04:05"))
	}
	return justify(left, mutedStyle.Render(right), m.width)
}

func (m *Model) stateLabel() string {
	current := m.feeds[m.section]
	switch {
	case current.stopped:
		return colored(styles.ColorDanger, "✗ "+text("state.stopped"))
	case current.err != nil:
		return colored(styles.ColorWarning, "↻ "+text("state.retrying"))
	case m.section == logsSection && m.paused:
		return colored(styles.ColorWarning, "‖ "+text("state.paused")) + mutedStyle.Render(newLabel(len(m.pending)))
	case current.updatedAt.IsZero():
		return mutedStyle.Render("◌ " + i18n.T("common.loading"))
	case m.section == logsSection:
		return colored(styles.ColorSuccess, "● "+text("state.live")) + mutedStyle.Render(newLabel(m.unseen))
	default:
		return mutedStyle.Render(textf("state.every", "Interval", summaryInterval))
	}
}

func newLabel(count int) string {
	if count == 0 {
		return ""
	}
	return "  " + textf("state.new", "Count", count)
}

func (m *Model) queryLine() string {
	query := mutedStyle.Render("› " + text("all_logs"))
	if m.query != "" {
		query = accentStyle.Render("› ") + termtext.Line(m.query)
	}
	picker := m.rangePicker()
	return justify(ansi.Truncate(query, max(m.width-ansi.StringWidth(picker)-1, 1), "…"), picker, m.width)
}

func (m *Model) rangePicker() string {
	labels := make([]string, 0, len(timeRanges))
	for _, r := range timeRanges {
		style := mutedStyle
		if r.duration == m.since {
			style = accentStyle.Bold(true).Underline(true)
		}
		labels = append(labels, style.Render(r.label))
	}
	return strings.Join(labels, " ")
}

func (m *Model) noticeLine() string {
	switch {
	case m.notice != "":
		return colored(styles.ColorWarning, termtext.Line(m.notice))
	case m.feeds[m.section].err != nil:
		return colored(styles.ColorDanger, termtext.Line(m.feeds[m.section].err.Error()))
	case m.section == logsSection && m.older.loading:
		return mutedStyle.Render(text("notice.loading_older"))
	case m.section == logsSection && m.missed:
		return colored(styles.ColorWarning, text("notice.missed"))
	case m.section == patternsSection && m.ignoredFilters != "":
		return colored(styles.ColorWarning, textf("notice.ignored_filters", "Filters", termtext.Line(m.ignoredFilters)))
	default:
		return ""
	}
}

func (m *Model) footer() []string {
	id := ""
	switch m.editor {
	case noEditor:
		return nil
	case queryEditor:
		id = "editor.search"
	case filterEditor:
		id = "editor.add_filter"
	case lastFilterEditor:
		id = "editor.edit_filter"
	case nameEditor:
		id = "editor.save"
	}
	title := text(id) + " · " + text("editor.keys")
	if len(m.savedNames) > 0 {
		title += " · @" + strings.Join(m.savedNames, " @")
	}
	return panel(title, []string{m.input.View()}, m.width, editorHeight, styles.ColorHighlight)
}

func (m *Model) body() []string {
	height := m.bodyHeight()
	listWidth, detailWidth := m.columns()
	var list, details []string
	if listWidth > 0 {
		list = panel(m.listTitle(), m.listLines(listWidth-2, height-2), listWidth, height, styles.ColorBorder)
	}
	if detailWidth > 0 {
		lines := m.detailLines(detailWidth - 4)
		scroll := min(m.detailScroll, m.maxDetailScroll(len(lines)))
		details = panel(text("field.details"), indent(lines[scroll:]), detailWidth, height, styles.ColorHighlight)
	}
	if list == nil {
		return details
	}
	for i := range details {
		list[i] += details[i]
	}
	return list
}

// columns returns the widths of the list and of the details; narrow terminals show one at a time.
func (m *Model) columns() (list, details int) {
	switch {
	case !m.details || m.rowCount() == 0 || m.section == countsSection:
		return m.width, 0
	case m.width < splitWidth:
		return 0, m.width
	default:
		details = m.width * 2 / 5
		return m.width - details, details
	}
}

func (m *Model) listTitle() string {
	if m.section == patternsSection {
		return text("list.patterns")
	}
	if m.section == countsSection {
		return textf("list.counts", "Field", fieldLabel(m.countField), "Count", m.countTotal)
	}
	var errorCount, warnCount int
	for _, entry := range m.entries {
		switch severityGroup(entry.Severity) {
		case "error":
			errorCount++
		case "warn":
			warnCount++
		}
	}
	return textf("list.logs", "Errors", errorCount, "Warnings", warnCount)
}

func (m *Model) tableColumns(width int) []column {
	service := max(min(width/6, 24), 10)
	columns := []column{{heading("time"), 12}, {heading("level"), 5}, {heading("service"), service}, {heading("message"), 0}}
	switch m.section {
	case patternsSection:
		columns = []column{{heading("count"), 9}, {heading("change"), 8}, {heading("level"), 5}, {heading("service"), service}, {heading("pattern"), 0}}
	case countsSection:
		columns = []column{{strings.ToUpper(fieldLabel(m.countField)), width / 3}, {heading("count"), 10}, {heading("share"), 6}, {"", 0}}
	}
	used := 2
	for _, c := range columns[:len(columns)-1] {
		used += c.width + 2
	}
	columns[len(columns)-1].width = max(width-used, 1)
	return columns
}

func heading(field string) string {
	return strings.ToUpper(text("field." + field))
}

func (m *Model) rowCells(index int) []cell {
	if m.section == countsSection {
		return m.countCells(m.counts[index])
	}
	if m.section == patternsSection {
		pattern := m.patterns[index]
		return []cell{
			{text: strconv.FormatInt(pattern.Total, 10), style: boldStyle},
			changeCell(pattern.ChangePercent),
			severityCell(pattern.MaxSeverity),
			{text: termtext.Line(pattern.Service), style: styles.Info},
			{text: patternLabel(pattern), style: plainStyle, searchable: true},
		}
	}
	entry := m.entries[index]
	return []cell{
		{text: m.format(entry.Timestamp, timeLayout), style: mutedStyle},
		severityCell(entry.Severity),
		{text: termtext.Line(entry.Service), style: styles.Info},
		{text: termtext.Line(entry.Body), style: plainStyle, searchable: true},
	}
}

func (m *Model) countCells(count api.LogCount) []cell {
	value := cell{text: termtext.Line(count.Value), style: styles.Info}
	if m.countField == "severity" {
		value = severityCell(count.Value)
	}
	if value.text == "" {
		value = cell{text: text("empty.value"), style: mutedStyle}
	}
	return []cell{
		value,
		{text: strconv.FormatInt(count.Count, 10), style: boldStyle},
		{text: fmt.Sprintf("%.1f%%", 100*float64(count.Count)/float64(max(m.countTotal, 1))), style: mutedStyle},
		{text: strings.Repeat("█", int(maxBarWidth*count.Count/max(m.counts[0].Count, 1))), style: accentStyle},
	}
}

func patternLabel(pattern api.LogPattern) string {
	label := termtext.Line(pattern.Template)
	if len(pattern.Detectors) > 0 {
		label = "⚑ " + termtext.Line(strings.Join(pattern.Detectors, ", ")) + " · " + label
	}
	return label
}

func changeCell(change *int64) cell {
	switch {
	case change == nil:
		return cell{text: "–", style: mutedStyle}
	case *change > 0:
		return cell{text: fmt.Sprintf("▲ %d%%", *change), style: styles.Warning}
	case *change < 0:
		return cell{text: fmt.Sprintf("▼ %d%%", -*change), style: styles.Success}
	default:
		return cell{text: "0%", style: mutedStyle}
	}
}

func severityGroup(severity string) string {
	severity = strings.ToLower(severity)
	switch {
	case strings.HasPrefix(severity, "err"), strings.HasPrefix(severity, "fatal"), strings.HasPrefix(severity, "crit"),
		strings.HasPrefix(severity, "alert"), strings.HasPrefix(severity, "emerg"), strings.HasPrefix(severity, "panic"):
		return "error"
	case strings.HasPrefix(severity, "warn"):
		return "warn"
	case strings.HasPrefix(severity, "info"), strings.HasPrefix(severity, "notice"):
		return "info"
	default:
		return ""
	}
}

func severityCell(severity string) cell {
	style := mutedStyle
	switch severityGroup(severity) {
	case "error":
		style = styles.Danger.Bold(true)
	case "warn":
		style = styles.Warning
	case "info":
		style = styles.Success
	}
	return cell{text: termtext.Line(severity), style: style}
}

func (m *Model) listLines(width, height int) []string {
	columns := m.tableColumns(width)
	header := make([]cell, len(columns))
	for i, c := range columns {
		header[i] = cell{text: c.title, style: mutedStyle.Bold(true)}
	}
	lines := m.rowLines(columns, header, false)
	if m.rowCount() == 0 {
		return append(lines, "", "  "+mutedStyle.Render(m.emptyMessage()))
	}
	selected, offset := m.position()
	for i := *offset; i < m.rowCount() && len(lines) < height; i++ {
		lines = append(lines, m.rowLines(columns, m.rowCells(i), i == *selected)...)
	}
	return lines
}

func (m *Model) emptyMessage() string {
	current := m.feeds[m.section]
	switch {
	case current.err != nil:
		return text("empty.error")
	case current.updatedAt.IsZero():
		return i18n.T("common.loading")
	case m.section == logsSection:
		return text("empty.logs")
	default:
		return text("empty.range")
	}
}

func (m *Model) rowLines(columns []column, cells []cell, selected bool) []string {
	last := len(cells) - 1
	messages := m.messageLines(cells[last].text, columns[last].width)
	lines := make([]string, len(messages))
	for n, message := range messages {
		marker, gap := "  ", "  "
		if selected {
			marker, gap = selectedStyle.Foreground(styles.ColorHighlight).Render("▌ "), selectedStyle.Render("  ")
		}
		var line strings.Builder
		line.WriteString(marker)
		for i, c := range columns {
			text := cells[i].text
			switch {
			case i == last:
				text = message
			case n > 0:
				text = ""
			}
			style := cells[i].style
			if selected {
				style = style.Background(selectedStyle.GetBackground()).Bold(true)
				if i == last {
					style = style.Foreground(styles.ColorText)
				}
			}
			if text = fit(text, c.width); cells[i].searchable {
				line.WriteString(m.highlight(text, style))
			} else {
				line.WriteString(style.Render(text))
			}
			if i < last {
				line.WriteString(gap)
			}
		}
		lines[n] = line.String()
	}
	return lines
}

// highlight renders text so that the words of the query stand out.
func (m *Model) highlight(text string, style lipgloss.Style) string {
	if m.matches == nil {
		return style.Render(text)
	}
	var out strings.Builder
	end := 0
	for _, match := range m.matches.FindAllStringIndex(text, -1) {
		out.WriteString(style.Render(text[end:match[0]]))
		out.WriteString(matchStyle.Render(text[match[0]:match[1]]))
		end = match[1]
	}
	out.WriteString(style.Render(text[end:]))
	return out.String()
}

func (m *Model) messageLines(message string, width int) []string {
	if !m.wrap || ansi.StringWidth(message) <= width {
		return []string{message}
	}
	lines := strings.Split(ansi.Wrap(message, width, ""), "\n")
	if len(lines) > maxWrappedLines {
		lines[maxWrappedLines-1] = ansi.Truncate(lines[maxWrappedLines-1], width-1, "") + "…"
		lines = lines[:maxWrappedLines]
	}
	return lines
}

// scrollToSelection keeps the selected row on screen, and the details from scrolling past their end.
func (m *Model) scrollToSelection() {
	listWidth, detailWidth := m.columns()
	if detailWidth > 0 {
		m.detailScroll = min(m.detailScroll, m.maxDetailScroll(len(m.detailLines(detailWidth-4))))
	}
	if listWidth == 0 {
		return
	}
	columns := m.tableColumns(listWidth - 2)
	messageWidth := columns[len(columns)-1].width
	available := m.listHeight()
	selectedRow, firstRow := m.position()
	selected := *selectedRow
	offset := min(*firstRow, selected)
	if m.rowCount() == 0 {
		offset = 0
	} else {
		used := 0
		for first := selected; first >= offset; first-- {
			cells := m.rowCells(first)
			used += len(m.messageLines(cells[len(cells)-1].text, messageWidth))
			if used > available {
				offset = min(first+1, selected)
				break
			}
		}
	}
	*firstRow = offset
}

// listHeight is the space for rows inside the panel border and below the column titles.
func (m *Model) listHeight() int {
	return max(m.bodyHeight()-3, 1)
}

func (m *Model) maxDetailScroll(lines int) int {
	return max(lines-(m.bodyHeight()-2), 0)
}

func (m *Model) pageStep() int {
	return max(m.listHeight()/2, 1)
}

func (m *Model) detailLines(width int) []string {
	if m.section == patternsSection {
		return m.patternDetails(m.patterns[m.selectedPattern], width)
	}
	return m.logDetails(m.entries[m.selected], width)
}

func (m *Model) logDetails(entry api.LogEntry, width int) []string {
	lines := fieldLines([][2]string{
		{text("field.time"), m.format(entry.Timestamp, "2006-01-02 "+timeLayout+" MST")},
		{text("field.level"), entry.Severity},
		{text("field.service"), entry.Service},
		{text("field.index"), entry.Index},
		{text("field.trace"), entry.TraceID},
		{text("field.span"), entry.SpanID},
		{text("field.pattern"), entry.PatternHash},
	}, width)
	lines = append(lines, block(text("field.message"), m.messageBlock(entry.Body, width))...)
	lines = append(lines, block(text("field.attributes"), attributeLines(entry.Attributes, width))...)
	return append(lines, block(text("field.resource"), attributeLines(entry.ResourceAttributes, width))...)
}

func (m *Model) patternDetails(pattern api.LogPattern, width int) []string {
	firstSeen := ""
	if pattern.FirstSeen != nil {
		firstSeen = m.format(*pattern.FirstSeen, "2006-01-02 15:04:05 MST")
	}
	previous := ""
	if pattern.PreviousTotal != nil {
		previous = strconv.FormatInt(*pattern.PreviousTotal, 10)
	}
	lines := fieldLines([][2]string{
		{text("field.service"), pattern.Service},
		{text("field.count"), strconv.FormatInt(pattern.Total, 10)},
		{text("field.previous"), previous},
		{text("field.errors"), strconv.FormatInt(pattern.Errors, 10)},
		{text("field.warnings"), strconv.FormatInt(pattern.Warnings, 10)},
		{text("field.level"), pattern.MaxSeverity},
		{text("field.first_seen"), firstSeen},
		{text("field.flagged"), strings.Join(pattern.Detectors, ", ")},
		{text("field.pattern"), pattern.PatternHash},
	}, width)
	return append(lines, block(text("field.example"), m.messageBlock(pattern.Template, width))...)
}

func fieldLines(fields [][2]string, width int) []string {
	labelWidth := 11
	for _, field := range fields {
		labelWidth = max(labelWidth, ansi.StringWidth(field[0])+1)
	}
	var lines []string
	for _, field := range fields {
		value := termtext.Line(field[1])
		if value == "" {
			continue
		}
		for i, part := range strings.Split(ansi.Hardwrap(value, max(width-labelWidth, 1), true), "\n") {
			label := ""
			if i == 0 {
				label = field[0]
			}
			lines = append(lines, mutedStyle.Render(fit(label, labelWidth))+part)
		}
	}
	return lines
}

func attributeLines(attributes map[string]string, width int) []string {
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(attributes)) {
		text := styles.Info.Render(termtext.Line(key)) + mutedStyle.Render(" = ") + termtext.Line(attributes[key])
		lines = append(lines, strings.Split(ansi.Wrap(text, width, ""), "\n")...)
	}
	return lines
}

func (m *Model) messageBlock(body string, width int) []string {
	var formatted bytes.Buffer
	if json.Indent(&formatted, []byte(body), "", "  ") == nil && strings.HasPrefix(strings.TrimSpace(body), "{") {
		body = formatted.String()
	}
	lines := strings.Split(ansi.Wrap(strings.TrimSpace(termtext.Clean(body)), width, ""), "\n")
	for i, line := range lines {
		lines[i] = m.highlight(line, plainStyle)
	}
	return lines
}

func block(title string, lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	return append([]string{"", accentStyle.Bold(true).Render(title)}, lines...)
}

func indent(lines []string) []string {
	indented := make([]string, len(lines))
	for i, line := range lines {
		indented[i] = " " + line
	}
	return indented
}

func colored(c color.Color, text string) string {
	return lipgloss.NewStyle().Foreground(c).Render(text)
}

// panel draws a titled border of exactly width by height cells around lines.
func panel(title string, lines []string, width, height int, c color.Color) []string {
	inner := width - 2
	title = ansi.Truncate(title, max(inner-3, 0), "…")
	top := colored(c, "╭─ "+title+" "+strings.Repeat("─", max(inner-3-ansi.StringWidth(title), 0))+"╮")
	out := make([]string, 0, height)
	out = append(out, top)
	for i := 0; i < height-2; i++ {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		out = append(out, colored(c, "│")+fit(line, inner)+colored(c, "│"))
	}
	return append(out, colored(c, "╰"+strings.Repeat("─", inner)+"╯"))
}

// fit cuts or pads text to exactly width cells.
func fit(text string, width int) string {
	text = ansi.Truncate(text, width, "…")
	return text + strings.Repeat(" ", max(width-ansi.StringWidth(text), 0))
}

func justify(left, right string, width int) string {
	gap := width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return left
	}
	return left + strings.Repeat(" ", gap) + right
}
