package app

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rivo/tview"
)

const (
	styleReset           = "[-:-:-]"
	userPromptForeground = "#ffffff"
	userPromptBackground = "#242424"
	userPromptSidePad    = 2
)

type messageBlock struct {
	ID   string
	Text string
}

type MessagesControl struct {
	view          *tview.TextView
	blocks        []messageBlock
	version       uint64
	mu            sync.Mutex
	uiUpdateAsync func(func())
}

func NewMessagesControl(redraw func(), uiUpdateAsync func(func())) *MessagesControl {
	view := tview.NewTextView().
		SetDynamicColors(true).
		SetRegions(false).
		SetWrap(true)
	view.SetBorder(false)
	view.SetChangedFunc(func() { redraw() })

	return &MessagesControl{
		view:          view,
		uiUpdateAsync: uiUpdateAsync,
	}
}

func (mc *MessagesControl) View() *tview.TextView {
	return mc.view
}

func (mc *MessagesControl) Append(s string) {
	if s == "" {
		return
	}
	mc.mu.Lock()
	mc.blocks = append(mc.blocks, messageBlock{Text: s})
	text, ver := mc.nextSnapshotLocked()
	mc.mu.Unlock()

	mc.renderSnapshotAsync(text, ver)
}

func (mc *MessagesControl) AppendUserMessage(raw string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}

	_, _, width, _ := mc.view.GetInnerRect()
	message := formatUserPromptBlock(width, trimmed)
	mc.Append(message)
}

func (mc *MessagesControl) SetInitial(text string) {
	mc.mu.Lock()
	mc.blocks = []messageBlock{{Text: text}}
	snapshot, ver := mc.nextSnapshotLocked()
	mc.mu.Unlock()

	mc.renderSnapshotAsync(snapshot, ver)
}

func (mc *MessagesControl) UpsertBlock(id, text string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}

	mc.mu.Lock()
	found := false
	for idx := range mc.blocks {
		if mc.blocks[idx].ID == id {
			mc.blocks[idx].Text = text
			found = true
			break
		}
	}
	if !found {
		mc.blocks = append(mc.blocks, messageBlock{ID: id, Text: text})
	}
	snapshot, ver := mc.nextSnapshotLocked()
	mc.mu.Unlock()

	mc.renderSnapshotAsync(snapshot, ver)
}

func (mc *MessagesControl) RemoveBlock(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}

	mc.mu.Lock()
	next := make([]messageBlock, 0, len(mc.blocks))
	for _, block := range mc.blocks {
		if block.ID == id {
			continue
		}
		next = append(next, block)
	}
	mc.blocks = next
	snapshot, ver := mc.nextSnapshotLocked()
	mc.mu.Unlock()

	mc.renderSnapshotAsync(snapshot, ver)
}

func (mc *MessagesControl) StartWaitingIndicator(blockID string) func() {
	blockID = strings.TrimSpace(blockID)
	if blockID == "" {
		return func() {}
	}

	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			mc.RemoveBlock(blockID)
		})
	}

	mc.UpsertBlock(blockID, formatWaitingLine(0))

	go func() {
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()

		step := 0
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				step++
				mc.UpsertBlock(blockID, formatWaitingLine(step))
			}
		}
	}()

	return stop
}

func (mc *MessagesControl) renderSnapshotAsync(snapshot string, ver uint64) {
	mc.uiUpdateAsync(func() {
		mc.mu.Lock()
		current := mc.version
		mc.mu.Unlock()
		if ver != current {
			return
		}

		mc.view.SetText(snapshot)
		mc.view.ScrollToEnd()
	})
}

func (mc *MessagesControl) renderTextLocked() string {
	if len(mc.blocks) == 0 {
		return ""
	}
	var builder strings.Builder
	for _, block := range mc.blocks {
		builder.WriteString(block.Text)
	}
	return builder.String()
}

func (mc *MessagesControl) nextSnapshotLocked() (string, uint64) {
	snapshot := mc.renderTextLocked()
	mc.version++
	return snapshot, mc.version
}

func formatWaitingLine(step int) string {
	return fmt.Sprintf("[gray]%s[-]\n", tview.Escape(rollingDotsFrame(step)))
}

func formatUserPromptBlock(width int, raw string) string {
	if width <= 0 {
		width = 80
	}

	text := tview.Escape(strings.TrimSpace(raw))
	if text == "" {
		return ""
	}

	leftPad := max(userPromptSidePad, 0)
	if leftPad >= width {
		leftPad = 0
	}
	contentWidth := width - leftPad
	if contentWidth <= 0 {
		contentWidth = width
		leftPad = 0
	}

	lines := tview.WordWrap(text, contentWidth)
	tagPrefix := fmt.Sprintf("[%s:%s]", userPromptForeground, userPromptBackground)
	reset := styleReset

	var builder strings.Builder
	builder.WriteString(styleReset)
	builder.WriteString("\n")
	builder.WriteString(tagPrefix)
	builder.WriteString(strings.Repeat(" ", width))
	builder.WriteString(reset)
	builder.WriteString("\n")

	for _, line := range lines {
		lineWidth := tview.TaggedStringWidth(line)
		padding := max(contentWidth-lineWidth, 0)

		builder.WriteString(tagPrefix)
		if leftPad > 0 {
			builder.WriteString(strings.Repeat(" ", leftPad))
		}
		builder.WriteString(line)
		if padding > 0 {
			builder.WriteString(strings.Repeat(" ", padding))
		}
		builder.WriteString(reset)
		builder.WriteString("\n")
	}

	builder.WriteString(tagPrefix)
	builder.WriteString(strings.Repeat(" ", width))
	builder.WriteString(reset)
	builder.WriteString("\n")

	return builder.String()
}

func rollingDotsFrame(step int) string {
	const (
		width    = 18
		dotCount = 6
	)

	cells := make([]rune, width)
	for idx := range cells {
		cells[idx] = ' '
	}

	cycle := width + dotCount
	start := step%cycle - dotCount
	for i := range dotCount {
		pos := start + i
		if pos >= 0 && pos < width {
			cells[pos] = '.'
		}
	}

	return string(cells)
}
