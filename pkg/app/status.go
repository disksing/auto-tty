package app

import (
	"fmt"
	"strings"

	"github.com/rivo/tview"
)

type StatusControl struct {
	view          *tview.TextView
	uiUpdateAsync func(func())
	modeInfoFn    func() (runMode, string)
}

func NewStatusControl(uiUpdateAsync func(func()), modeInfoFn func() (runMode, string)) *StatusControl {
	view := tview.NewTextView().
		SetDynamicColors(true).
		SetWrap(false)

	return &StatusControl{
		view:          view,
		uiUpdateAsync: uiUpdateAsync,
		modeInfoFn:    modeInfoFn,
	}
}

func (sc *StatusControl) View() *tview.TextView {
	return sc.view
}

func (sc *StatusControl) Render() {
	sc.render()
}

func (sc *StatusControl) render() {
	aiMode, contextLine := sc.modeInfoFn()

	controllerText := "Human"
	if aiMode == runModeAIControl {
		controllerText = "AI"
	}
	stealthText := "OFF"
	if aiMode == runModeStealth {
		stealthText = "ON"
	}
	leftText := fmt.Sprintf("Controller: %s | Stealth: %s | Ctrl+H for help", controllerText, stealthText)
	rightText := "100% context left"
	if strings.TrimSpace(contextLine) != "" {
		rightText = contextLine
	}
	sc.uiUpdateAsync(func() {
		_, _, width, _ := sc.view.GetRect()
		sc.view.SetText(composeStatusLine(leftText, rightText, width))
	})
}

func composeStatusLine(left, right string, width int) string {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" {
		left = "-"
	}
	if right == "" {
		if width <= 0 {
			return left
		}
		return truncateRunes(left, width)
	}
	if width <= 0 {
		return left + " | " + right
	}

	left = truncateRunes(left, width)
	leftLen := len([]rune(left))
	if leftLen >= width {
		return left
	}

	remaining := width - leftLen - 1
	if remaining <= 0 {
		return left
	}
	right = truncateRunes(right, remaining)
	padding := max(width-leftLen-len([]rune(right)), 1)
	line := left + strings.Repeat(" ", padding) + right
	return truncateRunes(line, width)
}

func truncateRunes(text string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}
