package topicconfig

import (
	"strings"
	"testing"
)

func TestConfigDurationDisplayAndEdit(t *testing.T) {
	for _, tc := range []struct{ raw, display, edit string }{
		{"0", "0ms", "0ms"},
		{"999", "999ms", "999ms"},
		{"1000", "1s", "1s"},
		{"59999", "59.999s", "59.999s"},
		{"60000", "1m", "1m"},
		{"60001", "≈1m", "60001"},
		{"90000", "1.5m", "1.5m"},
		{"3600000", "1h", "1h"},
		{"5400000", "1.5h", "1.5h"},
		{"86400000", "1d", "1d"},
		{"103680000", "1.2d", "1.2d"},
		{"604800000", "1w", "1w"},
		{"907200000", "1.5w", "1.5w"},
		{"2592000000", "1mo", "1mo"},
		{"3931200000", "≈1.517mo", "3931200000"},
		{"9223372036854775807", "≈3558399705.577mo", "9223372036854775807"},
		{"-1", "Unlimited", "-1"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			const key = "retention.ms"
			if got := Human(key, tc.raw); got != tc.display {
				t.Errorf("display = %q, want %q", got, tc.display)
			}
			edit := EditValue(key, tc.raw)
			if edit != tc.edit {
				t.Errorf("edit = %q, want %q", edit, tc.edit)
			}
			if got, err := Parse(key, edit); err != nil || got != tc.raw {
				t.Fatalf("parsing unchanged %q returned %q, %v; want %q", edit, got, err, tc.raw)
			}
		})
	}
}

func TestConfigDurationUnitInput(t *testing.T) {
	for input, want := range map[string]string{
		"1.2d": "103680000", "6.5w": "3931200000", "1mo": "2592000000",
		"1mo1m": "2592060000", "1.5mo": "3888000000", "30d": "2592000000",
	} {
		if got, err := Parse("retention.ms", input); err != nil || got != want {
			t.Errorf("parse %q = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, invalid := range []string{"1month", "2mos", "1mo1", "-2ms", "0.0001s", "3558399706mo"} {
		if v, err := Parse("retention.ms", invalid); err == nil {
			t.Errorf("invalid %q accepted as %q", invalid, v)
		}
	}
	if v, err := Parse("local.retention.ms", "-2"); err != nil || v != "-2" {
		t.Errorf("local retention sentinel = %q, %v", v, err)
	}
}

func TestDescribeConfigValue(t *testing.T) {
	for _, tc := range []struct{ key, raw, want string }{
		{"retention.ms", "60001", "≈1m (60001 ms)"},
		{"retention.ms", "-1", "Unlimited (-1)"},
		{"local.retention.ms", "-2", "Use retention.ms (-2)"},
		{"other.ms", "-1", "-1"},
		{"other.ms", "unexpected", `"unexpected"`},
		{"cleanup.policy", "compact", `"compact"`},
	} {
		if got := Describe(tc.key, tc.raw); got != tc.want {
			t.Errorf("%s %q produced %q, want %q", tc.key, tc.raw, got, tc.want)
		}
	}
}

func TestConfigDurationExact(t *testing.T) {
	for input, want := range map[string]string{"1h30m": "5400000", "1.5s": "1500", "1w2d": "777600000", "-1": "-1", "9223372036854775807ms": "9223372036854775807", "0.5ms0.5ms": "1"} {
		got, err := Parse("retention.ms", input)
		if err != nil || got != want {
			t.Errorf("%q → %q (%v), want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"1.1ms", "9223372036854775808ms", "-2", "."} {
		if got, err := Parse("retention.ms", input); err == nil {
			t.Errorf("%q accepted as %q", input, got)
		}
	}
}

func TestSettingsCatalog(t *testing.T) {
	var previous string
	for _, h := range Settings {
		if h.Name <= previous || Lookup(h.Name).Name != h.Name || h.Help == "" || len(h.Examples) == 0 {
			t.Fatalf("incomplete, duplicate or out-of-order setting %q", h.Name)
		}
		previous = h.Name
		for _, example := range h.Examples {
			raw, err := Parse(h.Name, example)
			if err != nil {
				t.Errorf("%s example %q: %v", h.Name, example, err)
				continue
			}
			if got, err := Parse(h.Name, EditValue(h.Name, raw)); got != raw || err != nil {
				t.Errorf("%s changed from %q to %q on edit: %v", h.Name, raw, got, err)
			}
		}
	}
	if Lookup("custom.key").Name != "" || Lookup("cleanup.policy").Name == "" {
		t.Fatal("unexpected catalog lookup")
	}
}

func TestSizeInputAndLabels(t *testing.T) {
	for _, tc := range []struct{ value, raw, label string }{
		{"0", "0", "0 B"},
		{"1.5GiB", "1610612736", "1.5 GiB"},
		{"1 MB", "1000000", "≈976.563 KiB"},
		{"0.125 mib", "131072", "128.0 KiB"},
		{"9007199254740993B", "9007199254740993", "≈8 PiB"},
		{"-1", "-1", "Unlimited"},
		{"9223372036854775807", "9223372036854775807", "≈8 EiB"},
	} {
		const key = "retention.bytes"
		raw, err := Parse(key, tc.value)
		if err != nil || raw != tc.raw || Human(key, raw) != tc.label {
			t.Errorf("%s: %q (%v), label %q", tc.value, raw, err, Human(key, raw))
		}
		if restored, err := Parse(key, EditValue(key, raw)); err != nil || restored != tc.raw {
			t.Errorf("%s lost precision on edit: %q (%v)", tc.value, restored, err)
		}
	}
	for _, v := range []string{"-2", "-3", "8EiB", "0.1KiB", "1.5", "1m", "1XB", "1MiB2MiB", "", strings.Repeat("9", 256) + "GiB"} {
		if raw, err := Parse("retention.bytes", v); err == nil {
			t.Errorf("invalid size %q accepted as %q", v, raw)
		}
	}
	if label := Describe("local.retention.bytes", "-2"); label != "Use retention.bytes (-2)" {
		t.Errorf("local size sentinel: %q", label)
	}
	if raw, err := Parse("vendor.setting", "1GiB"); err != nil || raw != "1GiB" {
		t.Errorf("custom setting changed: %q (%v)", raw, err)
	}
}
