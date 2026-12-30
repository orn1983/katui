package topicconfig

import (
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

type unit struct {
	suffix string
	scale  int64
}

// Kafka stores elapsed milliseconds, so a month here is always 30 days.
var durations = []unit{
	{"ms", 1}, {"s", 1000}, {"m", 60_000}, {"h", 3_600_000},
	{"d", 86_400_000}, {"w", 604_800_000}, {"mo", 2_592_000_000},
}

var sizes = []unit{
	{"B", 1}, {"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30},
	{"TiB", 1 << 40}, {"PiB", 1 << 50}, {"EiB", 1 << 60},
}

var durationPart = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([a-z]+)`)
var sizeInput = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) *([KMGTPE]I?B|B)$`)

// Parse converts a UI value to the exact string sent to Kafka. The broker
// validates setting-specific ranges and dependencies during review.
func Parse(key, value string) (string, error) {
	value = strings.TrimSpace(value)
	duration := strings.HasSuffix(key, ".ms")
	if !duration && !strings.HasSuffix(key, ".bytes") {
		return value, nil
	}
	if len(value) > 256 {
		return "", errors.New("setting value is too long")
	}
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		if n >= -1 || n == -2 && (key == "local.retention.ms" || key == "local.retention.bytes") {
			return strconv.FormatInt(n, 10), nil
		}
		return "", errors.New("unsupported negative value for " + key)
	}
	if !duration {
		return parseSize(value)
	}
	total := new(big.Rat)
	for input := value; input != ""; {
		match := durationPart.FindStringSubmatch(input)
		var ms int64
		if match != nil {
			for _, u := range durations {
				if u.suffix == match[2] {
					ms = u.scale
					break
				}
			}
		}
		if ms == 0 {
			return "", errors.New("use integer milliseconds or a duration such as 1h30m, 1.2d or 1mo")
		}
		n, _ := new(big.Rat).SetString(match[1])
		total.Add(total, n.Mul(n, new(big.Rat).SetInt64(ms)))
		input = input[len(match[0]):]
	}
	if value == "" || !total.IsInt() || !total.Num().IsInt64() {
		return "", errors.New("duration must resolve to whole signed 64-bit milliseconds")
	}
	return total.Num().String(), nil
}

func parseSize(value string) (string, error) {
	match := sizeInput.FindStringSubmatch(strings.ToUpper(value))
	if match == nil {
		return "", errors.New("use integer bytes or a size such as 512KiB, 1.5GiB or 100MB")
	}
	suffix := match[2]
	scale := int64(1)
	if suffix != "B" {
		base := int64(1000)
		if suffix[1] == 'I' {
			base = 1024
		}
		power := strings.IndexByte("KMGTPE", suffix[0]) + 1
		for range power {
			scale *= base
		}
	}
	n, _ := new(big.Rat).SetString(match[1])
	n.Mul(n, new(big.Rat).SetInt64(scale))
	if !n.IsInt() || !n.Num().IsInt64() {
		return "", errors.New("size must resolve to whole signed 64-bit bytes")
	}
	return n.Num().String(), nil
}

// Human returns a compact label, or an empty string for non-unit settings.
func Human(key, raw string) string {
	units := durations
	size := strings.HasSuffix(key, ".bytes")
	if size {
		units = sizes
	} else if !strings.HasSuffix(key, ".ms") {
		return ""
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return ""
	}
	if n < 0 {
		base := strings.TrimPrefix(key, "local.")
		if base == "retention.ms" || base == "retention.bytes" {
			if n == -1 {
				return "Unlimited"
			}
			if n == -2 && key != base {
				return "Use " + base
			}
		}
		return raw
	}
	u := units[0]
	for _, candidate := range units[1:] {
		if n < candidate.scale {
			break
		}
		u = candidate
	}
	amount := big.NewRat(n, u.scale)
	// Mark rounding so the editor never substitutes a lossy value.
	places, exact := amount.FloatPrec()
	decimal := amount.FloatString(3)
	number := strings.TrimSuffix(strings.TrimRight(decimal, "0"), ".")
	if !exact || places > 3 {
		number = "≈" + number
	}
	if size {
		if u.scale > 1 && amount.IsInt() {
			number += ".0"
		}
		return number + " " + u.suffix
	}
	return number + u.suffix
}

func EditValue(key, raw string) string {
	label := Human(key, raw)
	if label == "" || strings.HasPrefix(label, "≈") || strings.HasPrefix(raw, "-") {
		return raw
	}
	return label
}

func Describe(key, raw string) string {
	label := Human(key, raw)
	if label == "" {
		return strconv.Quote(raw)
	}
	if strings.HasPrefix(raw, "-") {
		if label == raw {
			return raw
		}
		return label + " (" + raw + ")"
	}
	if strings.HasSuffix(key, ".bytes") {
		return label + " (" + raw + " bytes)"
	}
	return label + " (" + raw + " ms)"
}
