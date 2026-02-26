package app

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type InputControl struct {
	field *tview.InputField
	panel tview.Primitive
}

func NewInputControl(onSubmit func(string)) *InputControl {
	inputBackground := tcell.NewRGBColor(36, 36, 36)
	inputStyle := tcell.StyleDefault.Background(inputBackground).Foreground(tcell.ColorWhite)

	field := tview.NewInputField().
		SetLabel("> ").
		SetFieldWidth(0)
	field.SetFieldBackgroundColor(inputBackground)
	field.SetBackgroundColor(inputBackground)
	field.SetLabelStyle(inputStyle)
	field.SetFieldStyle(inputStyle)
	field.SetDoneFunc(func(key tcell.Key) {
		if key != tcell.KeyEnter {
			return
		}
		raw := strings.TrimSpace(field.GetText())
		field.SetText("")
		if raw == "" {
			return
		}
		onSubmit(raw)
	})

	inputTop := tview.NewBox().SetBackgroundColor(inputBackground)
	inputBottom := tview.NewBox().SetBackgroundColor(inputBackground)
	panel := tview.NewFlex().
		SetDirection(tview.FlexRow).
		AddItem(inputTop, 1, 0, false).
		AddItem(field, 1, 0, true).
		AddItem(inputBottom, 1, 0, false)

	return &InputControl{field: field, panel: panel}
}

func (ic *InputControl) Panel() tview.Primitive {
	return ic.panel
}

func (ic *InputControl) Field() *tview.InputField {
	return ic.field
}

func (ic *InputControl) SetDisabled(disabled bool) {
	ic.field.SetDisabled(disabled)
}

func (ic *InputControl) SetLabel(label string) {
	ic.field.SetLabel(label)
}

func (ic *InputControl) InRect(x, y int) bool {
	return primitiveInRect(ic.field, x, y) || primitiveInRect(ic.panel, x, y)
}
