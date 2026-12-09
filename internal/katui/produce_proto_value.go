package katui

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rivo/tview"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func (u *ui) editProtoScalar(title string, f protoreflect.FieldDescriptor, initial protoreflect.Value, save func(protoreflect.Value)) {
	form := tview.NewForm().SetItemPadding(0)
	var read func() (protoreflect.Value, error)
	var hint string
	switch f.Kind() {
	case protoreflect.BoolKind:
		index := 0
		if initial.IsValid() && initial.Bool() {
			index = 1
		}
		choices := dropdown(form, "Value", []string{"false", "true"}, index, nil)
		read = func() (protoreflect.Value, error) {
			selected, _ := choices.GetCurrentOption()
			return protoreflect.ValueOfBool(selected == 1), nil
		}
	case protoreflect.EnumKind:
		values := f.Enum().Values()
		names := make([]string, 0, values.Len())
		selected := 0
		for i := range values.Len() {
			names = append(names, string(values.Get(i).Name()))
			if initial.IsValid() && values.Get(i).Number() == initial.Enum() {
				selected = i
			}
		}
		choices := dropdown(form, "Value", names, selected, nil)
		read = func() (protoreflect.Value, error) {
			index, _ := choices.GetCurrentOption()
			if index < 0 || index >= values.Len() {
				return protoreflect.Value{}, fmt.Errorf("choose one of the enum values")
			}
			return protoreflect.ValueOfEnum(values.Get(index).Number()), nil
		}
	case protoreflect.StringKind:
		value := tview.NewTextArea().SetLabel("Value").SetSize(max(3, min(10, u.height-10)), 0)
		if initial.IsValid() {
			value.SetText(initial.String(), true)
		}
		form.AddFormItem(value)
		read = func() (protoreflect.Value, error) {
			return parseProtoScalar(f, value.GetText())
		}
		hint = "Enter inserts a newline. Alt+S saves the value."
	default:
		text := ""
		if initial.IsValid() {
			text = protoScalarText(f, initial)
		}
		input := field(form, "Value", text)
		if f.Kind() == protoreflect.BytesKind {
			input.SetPlaceholder("Base64")
			hint = "Enter bytes in Base64."
		}
		read = func() (protoreflect.Value, error) {
			return parseProtoScalar(f, input.GetText())
		}
	}
	d := u.dialog(title+" · "+protoValueKind(f), form, form)
	d.say(hint)
	d.button("Save", "Alt+S", func() {
		v, err := read()
		if err != nil {
			d.say(err.Error())
			return
		}
		d.close()
		save(v)
	})
	d.button("Cancel", "Esc", d.close)
}

func parseProtoScalar(field protoreflect.FieldDescriptor, text string) (protoreflect.Value, error) {
	kind := field.Kind()
	if kind == protoreflect.StringKind {
		if !utf8.ValidString(text) {
			return protoreflect.Value{}, fmt.Errorf("enter valid UTF-8 text")
		}
		return protoreflect.ValueOfString(text), nil
	}
	text = strings.TrimSpace(text)
	switch kind {
	case protoreflect.BoolKind:
		switch strings.ToLower(text) {
		case "true":
			return protoreflect.ValueOfBool(true), nil
		case "false":
			return protoreflect.ValueOfBool(false), nil
		}
		return protoreflect.Value{}, fmt.Errorf("enter true or false")
	case protoreflect.EnumKind:
		values := field.Enum().Values()
		if value := values.ByName(protoreflect.Name(text)); value != nil {
			return protoreflect.ValueOfEnum(value.Number()), nil
		}
		if n, err := strconv.ParseInt(text, 10, 32); err == nil {
			if value := values.ByNumber(protoreflect.EnumNumber(n)); value != nil {
				return protoreflect.ValueOfEnum(value.Number()), nil
			}
		}
		return protoreflect.Value{}, fmt.Errorf("enter a defined %s value, or press Esc then Enter to see the choices", field.Enum().Name())
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		n, err := strconv.ParseInt(text, 10, 32)
		if err == nil {
			return protoreflect.ValueOfInt32(int32(n)), nil
		}
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		n, err := strconv.ParseInt(text, 10, 64)
		if err == nil {
			return protoreflect.ValueOfInt64(n), nil
		}
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		n, err := strconv.ParseUint(text, 10, 32)
		if err == nil {
			return protoreflect.ValueOfUint32(uint32(n)), nil
		}
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		n, err := strconv.ParseUint(text, 10, 64)
		if err == nil {
			return protoreflect.ValueOfUint64(n), nil
		}
	case protoreflect.FloatKind:
		n, err := strconv.ParseFloat(text, 32)
		if err == nil {
			return protoreflect.ValueOfFloat32(float32(n)), nil
		}
	case protoreflect.DoubleKind:
		n, err := strconv.ParseFloat(text, 64)
		if err == nil {
			return protoreflect.ValueOfFloat64(n), nil
		}
	case protoreflect.BytesKind:
		value, err := base64.StdEncoding.DecodeString(text)
		if err == nil {
			return protoreflect.ValueOfBytes(value), nil
		}
		return protoreflect.Value{}, fmt.Errorf("enter valid Base64")
	}
	return protoreflect.Value{}, fmt.Errorf("enter a valid %s value", kind)
}
