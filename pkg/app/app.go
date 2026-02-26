package app

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/disksing/auto-tty/pkg/openaiapi"
	"github.com/disksing/auto-tty/pkg/ptyterm"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const (
	maxActionTailChars         = 72
	observeDispatchTick        = 250 * time.Millisecond
	observeScreenFlushInterval = 4 * time.Second
	actionKeyGap               = 250 * time.Millisecond
	maxScreenRows              = 28
	maxScreenCols              = 120
)

type runMode int

const (
	runModeAIControl runMode = iota
	runModeAIObserve
	runModeStealth
)

type appModel struct {
	appView  *tview.Application
	pty      *ptyterm.PtyControl
	messages *MessagesControl
	input    *InputControl
	status   *StatusControl

	aiClient *openaiapi.Client

	ctx    context.Context
	cancel context.CancelFunc

	aiMode atomic.Int32
}

func (m *appModel) setupUI() {
	m.pty.View().SetOnEnter(m.markLineObserveSync)

	m.messages = NewMessagesControl(
		func() { m.appView.Draw() },
		m.uiUpdateAsync,
	)
	m.input = NewInputControl(m.handleInput)
	m.status = NewStatusControl(m.uiUpdateAsync, m.statusModeInfo)

	m.appView.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		switch event.Key() {
		case tcell.KeyCtrlG:
			m.toggleControlMode()
			return nil
		case tcell.KeyCtrlS:
			m.toggleStealthMode()
			return nil
		case tcell.KeyCtrlH:
			m.showHelpMessage()
			return nil
		case tcell.KeyCtrlQ:
			m.appView.Stop()
			return nil
		}

		return event
	})
	m.appView.SetMouseCapture(func(event *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
		return m.routeMouseEvent(event, action)
	})
}

func (m *appModel) layout() tview.Primitive {
	flex := tview.NewFlex().SetDirection(tview.FlexRow)
	flex.AddItem(m.pty.View(), 0, 7, false)
	flex.AddItem(m.messages.View(), 0, 5, false)
	flex.AddItem(m.input.Panel(), 3, 1, true)
	flex.AddItem(m.status.View(), 1, 1, false)
	return flex
}

func (m *appModel) showHelpMessage() {
	m.messages.Append(fmt.Sprintf("\n[yellow][help][-]\n%s\n", strings.TrimSpace(helpMessage())))
}

func (m *appModel) shutdown() {
	m.cancel()
	m.pty.Shutdown()
}

func (m *appModel) readPTYLoop() {
	m.pty.ReadLoop(
		func(chunk string) {
			if m.aiModeSnapshot() == runModeAIObserve {
				m.pty.EnqueueObserveChunk(chunk)
			}
		},
		func(err error) {
			m.messages.Append(fmt.Sprintf("\n[red][system][-] PTY read error: %v\n", err))
		},
	)
}

func (m *appModel) handleInput(raw string) {
	switch m.aiModeSnapshot() {
	case runModeAIControl:
		m.askAIAndQueue(raw)
	case runModeAIObserve:
		m.askAIObservePrompt(raw)
	case runModeStealth:
		m.messages.AppendUserMessage(raw)
		m.messages.Append("[gray][system] AI is hidden in stealth mode.[-]\n")
	default:
		m.askAIAndQueue(raw)
	}
}

func (m *appModel) aiModeSnapshot() runMode {
	return runMode(m.aiMode.Load())
}

type focusTarget int

const (
	focusKeep focusTarget = iota
	focusInput
	focusPTY
)

func (m *appModel) setRuntimeMode(mode runMode, focus focusTarget) {
	previous := runMode(m.aiMode.Swap(int32(mode)))

	if mode != runModeAIObserve {
		m.pty.ResetObserveState()
	}

	m.uiUpdateAsync(func() {
		if mode == runModeStealth {
			m.input.SetDisabled(true)
		} else {
			m.input.SetDisabled(false)
		}

		switch focus {
		case focusInput:
			m.appView.SetFocus(m.input.Field())
		case focusPTY:
			m.appView.SetFocus(m.pty.View())
		}
		if focus == focusInput {
			m.input.SetLabel("> ")
		}
	})

	m.status.Render()
	if previous == mode {
		return
	}
	if m.aiClient != nil {
		switch mode {
		case runModeAIControl:
			m.aiClient.AppendRuntimeNote("runtime mode switched to CONTROL: AI executes tool calls and can operate terminal.")
		case runModeAIObserve:
			m.aiClient.AppendRuntimeNote("runtime mode switched to OBSERVE: user operates terminal, AI receives terminal updates and guides.")
		case runModeStealth:
			m.aiClient.AppendRuntimeNote("runtime mode switched to STEALTH: user operates terminal and terminal updates are hidden from AI.")
		}
	}
}

func (m *appModel) askAIAndQueue(prompt string) {
	if m.aiClient == nil {
		m.messages.Append("[red][system][-] AI client initialization failed\n")
		return
	}
	if !m.aiClient.TryBeginRequest() {
		m.messages.Append("[gray][system] AI request is already in progress[-]\n")
		return
	}

	m.messages.AppendUserMessage(prompt)
	waitingBlockID := fmt.Sprintf("waiting-block-%d", time.Now().UnixNano())
	stopWaiting := m.messages.StartWaitingIndicator(waitingBlockID)

	go func() {
		defer m.aiClient.EndRequest()
		defer stopWaiting()
		currentRoundBlockID := ""
		currentRoundReasoning := ""
		currentRoundReply := ""
		var currentLiveRenderer *liveActionRenderer

		renderRoundBlock := func() string {
			actionText := ""
			if currentLiveRenderer != nil {
				actionText = strings.TrimSpace(currentLiveRenderer.render())
			}

			var builder strings.Builder
			if strings.TrimSpace(currentRoundReasoning) != "" {
				builder.WriteString(formatBullet("[gray]. ", "  ", strings.TrimSpace(currentRoundReasoning)))
			}
			if strings.TrimSpace(currentRoundReply) != "" {
				builder.WriteString(formatBullet("[white]. ", "  ", strings.TrimSpace(currentRoundReply)))
			}
			if actionText != "" {
				builder.WriteString(indentLines(actionText, "  "))
			}
			return builder.String()
		}

		onRound := func(round int, toolCallCount int, assistantText string, reasoning string) {
			if toolCallCount <= 0 {
				reasoning = strings.TrimSpace(reasoning)
				assistantText = strings.TrimSpace(assistantText)
				if reasoning != "" {
					m.appendAIReasoning(reasoning)
				}
				if assistantText != "" {
					m.appendAIReply(assistantText)
				}
				currentRoundBlockID = ""
				currentLiveRenderer = nil
				currentRoundReasoning = ""
				currentRoundReply = ""
				return
			}

			reasoning = strings.TrimSpace(reasoning)
			assistantText = strings.TrimSpace(assistantText)

			currentRoundReasoning = reasoning
			currentRoundReply = assistantText
			currentRoundBlockID = fmt.Sprintf("round-block-%d", time.Now().UnixNano())
			currentLiveRenderer = newLiveActionRenderer(maxActionTailChars)
			text := renderRoundBlock()
			if strings.TrimSpace(text) != "" {
				m.messages.UpsertBlock(currentRoundBlockID, text)
			}
		}

		onAction := func(action openaiapi.Action) {
			if currentLiveRenderer == nil || strings.TrimSpace(currentRoundBlockID) == "" {
				currentRoundBlockID = fmt.Sprintf("round-block-%d", time.Now().UnixNano())
				currentLiveRenderer = newLiveActionRenderer(maxActionTailChars)
				text := renderRoundBlock()
				if strings.TrimSpace(text) != "" {
					m.messages.UpsertBlock(currentRoundBlockID, text)
				}
			}

			_ = currentLiveRenderer.Push(action)
			text := renderRoundBlock()
			if strings.TrimSpace(text) == "" {
				return
			}
			m.messages.UpsertBlock(currentRoundBlockID, text)
		}
		onRoundDone := func(round int) {
			if currentLiveRenderer == nil || strings.TrimSpace(currentRoundBlockID) == "" {
				return
			}
			_ = currentLiveRenderer.Finalize(nil)
			text := renderRoundBlock()
			if strings.TrimSpace(text) != "" {
				m.messages.UpsertBlock(currentRoundBlockID, text)
			}

			currentRoundBlockID = ""
			currentLiveRenderer = nil
			currentRoundReasoning = ""
			currentRoundReply = ""
		}
		onFirstResponse := func() {
			stopWaiting()
		}

		actions, _, _, _, err := m.aiClient.PlanActions(
			m.ctx,
			prompt,
			m.promptContextSnapshot(),
			onRound,
			onAction,
			onRoundDone,
			onFirstResponse,
		)
		if err != nil {
			onRoundDone(-1)
			m.messages.Append(fmt.Sprintf("[red][system][-] AI request failed: %s\n", tview.Escape(err.Error())))
			return
		}

		_ = actions
	}()
}

func (m *appModel) askAIObservePrompt(prompt string) {
	if m.aiClient == nil {
		m.messages.Append("[red][system][-] AI client initialization failed\n")
		return
	}
	if !m.aiClient.TryBeginRequest() {
		m.messages.Append("[gray][system] AI request is already in progress[-]\n")
		return
	}

	m.messages.AppendUserMessage(prompt)
	waitingBlockID := fmt.Sprintf("waiting-block-%d", time.Now().UnixNano())
	stopWaiting := m.messages.StartWaitingIndicator(waitingBlockID)

	go func() {
		defer m.aiClient.EndRequest()
		defer stopWaiting()

		pending := m.pty.TakePayloadForContext(maxScreenRows, maxScreenCols)
		if pending == "" {
			pending = m.promptContextSnapshot()
		}

		reply, reasoning, _, err := m.aiClient.ObserveTurn(m.ctx, pending, prompt, true)
		if err != nil {
			m.messages.Append(fmt.Sprintf("[red][system][-] AI observe request failed: %s\n", tview.Escape(err.Error())))
			return
		}
		reasoning = strings.TrimSpace(reasoning)
		reply = strings.TrimSpace(reply)
		if reasoning != "" {
			m.appendAIReasoning(reasoning)
		}
		if reply != "" {
			m.appendAIReply(reply)
		}
	}()
}

func (m *appModel) runObserveAutoTurn(payload string) (string, string, error) {
	waitingBlockID := fmt.Sprintf("waiting-block-%d", time.Now().UnixNano())
	stopWaiting := m.messages.StartWaitingIndicator(waitingBlockID)
	defer stopWaiting()

	reply, reasoning, _, err := m.aiClient.ObserveTurn(m.ctx, payload, "", false)
	return reply, reasoning, err
}

func (m *appModel) observeDispatchLoop() {
	ticker := time.NewTicker(observeDispatchTick)
	defer ticker.Stop()
	lastDispatch := time.Time{}

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			if m.aiModeSnapshot() != runModeAIObserve {
				continue
			}

			termCtx := m.pty.ContextSnapshot()
			if termCtx == ptyterm.ContextScreen {
				interval := observeScreenFlushInterval
				if !lastDispatch.IsZero() && time.Since(lastDispatch) < interval {
					continue
				}
				if !m.aiClient.TryBeginRequest() {
					continue
				}

				payload := m.pty.TakePayloadForContext(maxScreenRows, maxScreenCols)
				if strings.TrimSpace(payload) == "" {
					m.aiClient.EndRequest()
					continue
				}

				reply, reasoning, err := m.runObserveAutoTurn(payload)
				m.aiClient.EndRequest()
				lastDispatch = time.Now()
				if err != nil {
					m.messages.Append(fmt.Sprintf("[red][system][-] Observe sync failed: %s\n", tview.Escape(err.Error())))
					continue
				}
				reasoning = strings.TrimSpace(reasoning)
				reply = strings.TrimSpace(reply)
				if reasoning != "" {
					m.appendAIReasoning(reasoning)
				}
				if reply != "" {
					m.appendAIReply(reply)
				}
				continue
			}

			payload, ready := m.pty.TakeLinePayloadIfReady()
			if !ready || strings.TrimSpace(payload) == "" {
				continue
			}
			if !m.aiClient.TryBeginRequest() {
				m.pty.PushBuffer(payload)
				m.pty.RequeueLineSyncPending()
				continue
			}

			reply, reasoning, err := m.runObserveAutoTurn(payload)
			m.aiClient.EndRequest()
			if err != nil {
				m.pty.PushBuffer(payload)
				m.pty.RequeueLineSyncPending()
				m.messages.Append(fmt.Sprintf("[red][system][-] Observe sync failed: %s\n", tview.Escape(err.Error())))
				continue
			}
			reasoning = strings.TrimSpace(reasoning)
			reply = strings.TrimSpace(reply)
			if reasoning != "" {
				m.appendAIReasoning(reasoning)
			}
			if reply != "" {
				m.appendAIReply(reply)
			}
		}
	}
}

func (m *appModel) markLineObserveSync() {
	if m.aiModeSnapshot() != runModeAIObserve {
		return
	}
	m.pty.MarkLineSyncPending()
}

func (m *appModel) executeToolActionSync(ctx context.Context, action openaiapi.Action) (string, error) {
	keys := strings.TrimSpace(action.Value)
	if keys == "" {
		return "", nil
	}
	m.pty.AppendTranscript(fmt.Sprintf("[keys] %s\n", keys))
	return m.pty.ExecuteAction(ctx, keys, actionKeyGap)
}

func (m *appModel) statusModeInfo() (runMode, string) {
	mode := m.aiModeSnapshot()
	contextLine := ""
	if m.aiClient != nil {
		if snapshot := strings.TrimSpace(m.aiClient.ContextStatusLine()); snapshot != "" {
			contextLine = snapshot
		}
	}
	return mode, contextLine
}

func (m *appModel) uiUpdateAsync(fn func()) {
	if fn == nil {
		return
	}
	go m.appView.QueueUpdateDraw(fn)
}

func formatBullet(prefix, continuationIndent, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	escaped := tview.Escape(text)
	if continuationIndent == "" {
		continuationIndent = "  "
	}
	escaped = strings.ReplaceAll(escaped, "\n", "\n"+continuationIndent)
	return fmt.Sprintf("%s%s%s\n", prefix, escaped, styleReset)
}

func indentLines(text, indent string) string {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	if indent == "" {
		indent = "  "
	}
	return indent + strings.ReplaceAll(text, "\n", "\n"+indent) + "\n"
}

func (m *appModel) appendAIReply(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	m.messages.Append(formatBullet("[white]. ", "  ", text))
}

func (m *appModel) appendAIReasoning(reasoning string) {
	reasoning = strings.TrimSpace(reasoning)
	if reasoning == "" {
		return
	}
	m.messages.Append(formatBullet("[gray]. ", "  ", reasoning))
}

func helpMessage() string {
	return `
[yellow]Input[-]
  Any text              Chat with AI

Shortcuts:
  Ctrl+G                Switch Controller mode (click PTY area also switches to AI Observe)
  Ctrl+S                Toggle Stealth mode
  Ctrl+H                Show help in messages
  Ctrl+Q                Exit app
`

}

func startupASCIIArt() string {
	// Keep original leading spaces/newlines for proper ASCII art alignment.
	return `
               __              __  __
  ____ ___  __/ /_____        / /_/ /___  __
 / __ ` + "`" + `/ / / / __/ __ \______/ __/ __/ / / /
/ /_/ / /_/ / /_/ /_/ /_____/ /_/ /_/ /_/ /
\__,_/\__,_/\__/\____/      \__/\__/\__, /
                                   /____/
`
}

func (m *appModel) toggleControlMode() {
	switch m.aiModeSnapshot() {
	case runModeAIControl:
		m.setRuntimeMode(runModeAIObserve, focusKeep)
	case runModeAIObserve:
		m.setRuntimeMode(runModeAIControl, focusInput)
	case runModeStealth:
		m.setRuntimeMode(runModeAIControl, focusInput)
	default:
		m.setRuntimeMode(runModeAIControl, focusInput)
	}
}

func (m *appModel) toggleStealthMode() {
	switch m.aiModeSnapshot() {
	case runModeStealth:
		m.setRuntimeMode(runModeAIObserve, focusKeep)
	case runModeAIObserve:
		m.setRuntimeMode(runModeStealth, focusPTY)
	case runModeAIControl:
		m.setRuntimeMode(runModeStealth, focusPTY)
	default:
		m.setRuntimeMode(runModeStealth, focusPTY)
	}
}

func (m *appModel) routeMouseEvent(event *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
	if event == nil {
		return event, action
	}
	if action != tview.MouseLeftDown && action != tview.MouseLeftClick {
		return event, action
	}

	x, y := event.Position()
	inPTY := m.pty != nil && m.pty.View().InRect(x, y)
	inMessages := m.messages != nil && m.messages.View().InRect(x, y)
	inInput := m.input != nil && m.input.InRect(x, y)
	if !inPTY && !inMessages && !inInput {
		return event, action
	}

	switch m.aiModeSnapshot() {
	case runModeAIControl:
		if inPTY {
			m.setRuntimeMode(runModeAIObserve, focusPTY)
		} else {
			m.setRuntimeMode(runModeAIControl, focusInput)
		}
	case runModeAIObserve:
		if inPTY {
			m.setRuntimeMode(runModeAIObserve, focusPTY)
		} else {
			m.setRuntimeMode(runModeAIObserve, focusInput)
		}
	case runModeStealth:
		if inPTY {
			m.setRuntimeMode(runModeStealth, focusPTY)
		}
		// Ignore message/input clicks while stealth is on.
	default:
		return event, action
	}

	return nil, tview.MouseConsumed
}

func primitiveInRect(primitive tview.Primitive, x, y int) bool {
	if primitive == nil {
		return false
	}
	rectX, rectY, width, height := primitive.GetRect()
	return x >= rectX && x < rectX+width && y >= rectY && y < rectY+height
}

func (m *appModel) promptContextSnapshot() string {
	transcript := m.pty.TranscriptSnapshot()
	if m.pty.ContextSnapshot() != ptyterm.ContextScreen {
		return transcript
	}

	screenText, cursorText := m.pty.View().SnapshotForAI(maxScreenRows, maxScreenCols)
	if strings.TrimSpace(screenText) == "" {
		return transcript
	}

	return strings.TrimSpace(fmt.Sprintf("%s\n\n[screen snapshot]\n%s\n%s", transcript, screenText, cursorText))
}

type actionGroup struct {
	Operation string
	Actions   []string
	Pending   bool
}

func countOperationGroups(actions []openaiapi.Action) int {
	groups := groupActionsByOperation(actions, false)
	return len(groups)
}

func groupActionsByOperation(actions []openaiapi.Action, pendingLast bool) []actionGroup {
	groups := make([]actionGroup, 0)
	lastOperation := ""
	for _, action := range actions {
		value := strings.TrimSpace(openaiapi.FormatAction(action))
		if value == "" {
			continue
		}
		operation := openaiapi.ResolveOperation(action.Operation, &lastOperation)
		if len(groups) == 0 || groups[len(groups)-1].Operation != operation {
			groups = append(groups, actionGroup{
				Operation: operation,
				Actions:   make([]string, 0, 1),
				Pending:   false,
			})
		}
		last := len(groups) - 1
		groups[last].Actions = append(groups[last].Actions, value)
	}
	if pendingLast && len(groups) > 0 {
		groups[len(groups)-1].Pending = true
	}
	return groups
}

func formatActionGroupsForUI(groups []actionGroup, tailChars int) string {
	if len(groups) == 0 {
		return ""
	}
	if tailChars <= 0 {
		tailChars = maxActionTailChars
	}

	var builder strings.Builder
	for _, group := range groups {
		actionSummary := strings.Join(group.Actions, " ")
		actionSummary = tailRunes(actionSummary, tailChars)
		if group.Pending {
			if strings.TrimSpace(actionSummary) == "" {
				actionSummary = "..."
			} else {
				actionSummary += " ..."
			}
		}
		builder.WriteString(fmt.Sprintf(
			"[silver]. %s [-][gray][%s][-]\n",
			tview.Escape(group.Operation),
			tview.Escape("["+actionSummary+"]"),
		))
	}
	return builder.String()
}

func tailRunes(text string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= max {
		return string(runes)
	}
	if max <= 3 {
		return string(runes[len(runes)-max:])
	}
	return "..." + string(runes[len(runes)-(max-3):])
}

type liveActionRenderer struct {
	groups    []actionGroup
	tailChars int
}

func newLiveActionRenderer(tailChars int) *liveActionRenderer {
	if tailChars <= 0 {
		tailChars = maxActionTailChars
	}
	return &liveActionRenderer{
		groups:    make([]actionGroup, 0),
		tailChars: tailChars,
	}
}

func (r *liveActionRenderer) Push(action openaiapi.Action) string {
	if r == nil {
		return ""
	}
	value := strings.TrimSpace(openaiapi.FormatAction(action))
	if value == "" {
		return r.render()
	}

	operation := openaiapi.ResolveOperation(action.Operation, nil)
	if len(r.groups) == 0 || r.groups[len(r.groups)-1].Operation != operation {
		if len(r.groups) > 0 {
			r.groups[len(r.groups)-1].Pending = false
		}
		r.groups = append(r.groups, actionGroup{
			Operation: operation,
			Actions:   make([]string, 0, 1),
			Pending:   true,
		})
	}

	last := len(r.groups) - 1
	r.groups[last].Actions = append(r.groups[last].Actions, value)
	r.groups[last].Pending = true
	return r.render()
}

func (r *liveActionRenderer) Finalize(actions []openaiapi.Action) string {
	if r == nil {
		return ""
	}
	if len(r.groups) == 0 && len(actions) > 0 {
		r.groups = groupActionsByOperation(actions, false)
	}
	if len(r.groups) > 0 {
		r.groups[len(r.groups)-1].Pending = false
	}
	return r.render()
}

func (r *liveActionRenderer) render() string {
	if r == nil || len(r.groups) == 0 {
		return ""
	}
	return formatActionGroupsForUI(r.groups, r.tailChars)
}
