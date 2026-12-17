package katui

import (
	"context"
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
)

const (
	jsonObjectColor = tcell.ColorLightSkyBlue
	jsonArrayColor  = tcell.ColorThistle
	jsonStringColor = tcell.ColorPaleGreen
	jsonNumberColor = tcell.ColorWheat
	jsonBoolColor   = tcell.ColorLightSalmon
	jsonNullColor   = tcell.ColorSilver
)

const toggleColorLabel = "Toggle color"

func toggleColorText(off bool) string {
	if off {
		return "[silver]" + toggleColorLabel + "[-]"
	}
	return fmt.Sprintf("[%s]To[%s]gg[%s]le [%s]co[%s]lor[-]",
		jsonBoolColor, jsonNumberColor, jsonStringColor, jsonObjectColor, jsonArrayColor)
}

func jsonColorMode(mode string) bool {
	return treeMode(mode) || mode == "pretty" || mode == "proto-pretty" || mode == "auto"
}

// The ranges identify successfully formatted JSON within the displayed text.
// A comparison can also contain record labels and undecodable raw payloads.
type payloadJSONRange struct{ start, end int }

type jsonColorSpan struct {
	start, end int
	color      tcell.Color
}

// The formatter puts at most an object key and one value on each line.
// Short lines can be colored as they draw. Long lines are indexed off the UI
// thread so horizontal scrolling never has to scan an entire long string.
type jsonLineColors [2]jsonColorSpan

func (colors jsonLineColors) at(offset int) tcell.Color {
	for _, span := range colors {
		if offset >= span.start && offset < span.end {
			return span.color
		}
	}
	return tcell.ColorDefault
}

func colorJSONLine(ctx context.Context, line string) jsonLineColors {
	start := len(line) - len(strings.TrimLeft(line, " \t"))
	first := jsonTokenColor(ctx, line, start)
	if first.color == jsonStringColor && first.end < len(line) && line[first.end] == ':' {
		first.color = jsonObjectColor
		value := len(line) - len(strings.TrimLeft(line[first.end+1:], " \t"))
		return jsonLineColors{first, jsonTokenColor(ctx, line, value)}
	}
	return jsonLineColors{first}
}

func jsonTokenColor(ctx context.Context, line string, start int) jsonColorSpan {
	if start >= len(line) {
		return jsonColorSpan{}
	}
	text := line[start:]
	size := 1
	var color tcell.Color
	switch text[0] {
	case '"':
		color = jsonStringColor
		size = quotedJSONLength(ctx, text)
	case '{', '}':
		color = jsonObjectColor
		if strings.HasPrefix(text, "{}") {
			size = 2
		}
	case '[', ']':
		color = jsonArrayColor
		if strings.HasPrefix(text, "[]") {
			size = 2
		}
	case 't':
		color, size = jsonBoolColor, len("true")
	case 'f':
		color, size = jsonBoolColor, len("false")
	case 'n':
		color, size = jsonNullColor, len("null")
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		color = jsonNumberColor
		size = strings.IndexAny(text, " \t\r,]}\\")
		if size < 0 {
			size = len(text)
		}
	default:
		return jsonColorSpan{}
	}
	return jsonColorSpan{start, start + min(len(text), size), color}
}

func quotedJSONLength(ctx context.Context, text string) int {
	const checkInterval = 32 << 10
	checkAt := checkInterval
	for i := 1; i < len(text); i++ {
		if i >= checkAt {
			if ctx.Err() != nil {
				return i
			}
			checkAt = i + checkInterval
		}
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(text)
}
