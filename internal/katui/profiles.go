package katui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const preferenceFileLimit = 1 << 20

type protoProfile struct {
	Path    string   `json:"path"`
	Message string   `json:"message"`
	Framing string   `json:"framing"`
	Include []string `json:"include_paths,omitempty"`
}
type profile struct {
	Mode              string            `json:"mode,omitempty"`
	AutoloadLarge     bool              `json:"autoload_large,omitempty"`
	Columns           []string          `json:"csv_columns,omitempty"`
	Protobuf          *protoProfile     `json:"protobuf,omitempty"`
	ProtobufForgotten bool              `json:"protobuf_forgotten,omitempty"` // Don't restore a legacy browser copy.
	FieldFormats      map[string]string `json:"field_formats,omitempty"`
	Delimiter         string            `json:"csv_delimiter,omitempty"`
	Header            bool              `json:"csv_header,omitempty"`
	protoOverride     string
	temporaryFormats  bool
	formatOverrides   map[string]string // A blank value masks a saved rule.
	temporarySchema   bool
	temporaryColumns  bool
	schema            *loadedSchema
}

type topicProfiles struct {
	Topics map[string]profile `json:"topics"`
}
type preferenceFile struct {
	Version       int                      `json:"version"`
	Clusters      map[string]topicProfiles `json:"clusters"`
	JSONColorsOff bool                     `json:"json_colors_off,omitempty"`
	TreeWrap      *bool                    `json:"tree_wrap,omitempty"` // Unset keeps each client's original layout.
}

func (f preferenceFile) wrapEnabled() bool {
	return f.TreeWrap != nil && *f.TreeWrap
}

type preferences struct {
	path, cluster string
	file          preferenceFile
	err           error
	exists        bool
}

func inspectorPath() string { return defaultPath("XDG_CONFIG_HOME", ".config", "inspectors.json") }

func loadPreferences(path, cluster string) preferences {
	p := preferences{path: path, cluster: cluster, file: preferenceFile{Version: 1, Clusters: map[string]topicProfiles{}}}
	raw, err := readLimited(path, preferenceFileLimit)
	if errors.Is(err, os.ErrNotExist) {
		return p
	}
	if err == nil {
		var file preferenceFile
		err = json.Unmarshal(raw, &file)
		if err == nil {
			err = file.validate()
		}
		if err == nil {
			p.file = file
			p.exists = true
		}
	}
	if err != nil {
		p.err = fmt.Errorf("inspector preferences: %w", err)
	}
	return p
}

func (f preferenceFile) validate() error {
	if f.Version != 1 || f.Clusters == nil {
		return errors.New("unsupported inspector preferences format")
	}
	for name, cluster := range f.Clusters {
		for topic, p := range cluster.Topics {
			if err := p.validate(); err != nil {
				return fmt.Errorf("cluster %q topic %q: %w", name, topic, err)
			}
		}
	}
	return nil
}

func (p profile) validate() error {
	if p.Mode != "" && !validMode(p.Mode) {
		return fmt.Errorf("invalid mode %q", p.Mode)
	}
	if err := validateColumns(p.Columns); err != nil {
		return err
	}
	if p.Delimiter != "" && p.Delimiter != "Auto" {
		if _, err := delimiter(p.Delimiter, ""); err != nil {
			return err
		}
	}
	if proto := p.Protobuf; proto != nil && (proto.Path == "" || proto.Message == "" || proto.Framing != "raw" && proto.Framing != "confluent") {
		return errors.New("invalid Protobuf settings")
	}
	return nil
}

func validateColumns(cols []string) error {
	if len(cols) > 64 {
		return errors.New("at most 64 column names are allowed")
	}
	for i, c := range cols {
		if utf8.RuneCountInString(c) > 256 || strings.ContainsAny(c, "\r\n") {
			return fmt.Errorf("column %d must contain at most 256 characters on one line", i+1)
		}
	}
	return nil
}
func (u *ui) profile(topic string) profile {
	if p, ok := u.sessionProfiles[topic]; ok {
		return p
	}
	return u.prefs.topic(topic)
}

func (p preferences) saved(topic string) profile {
	return p.file.Clusters[p.cluster].Topics[topic]
}

func (prefs preferences) topic(topic string) profile {
	p := prefs.saved(topic)
	if p.Mode == "" {
		p.Mode = "raw"
		if p.Protobuf != nil {
			p.Mode = "proto-tree"
		}
	}
	if p.Delimiter == "" {
		p.Delimiter = "Auto"
	}
	return p
}

func (p *preferences) save(topic string, value profile, field string) error {
	var update func(*profile)
	switch field {
	case "mode":
		update = func(v *profile) { v.Mode = value.Mode }
	case "autoload_large":
		update = func(v *profile) { v.AutoloadLarge = value.AutoloadLarge }
	case "columns":
		update = func(v *profile) { v.Columns = value.Columns }
	case "header":
		update = func(v *profile) { v.Header = value.Header }
	case "delimiter":
		update = func(v *profile) { v.Delimiter = value.Delimiter }
	case "protobuf":
		update = func(v *profile) { v.Protobuf = value.Protobuf }
	case "field_formats":
		update = func(v *profile) { v.FieldFormats = value.FieldFormats }
	default:
		return fmt.Errorf("unknown inspector preference %q", field)
	}
	return p.edit(topic, update)
}

func (p *preferences) edit(topic string, change func(*profile)) error {
	return p.editChecked(topic, func(v *profile) error {
		change(v)
		return nil
	})
}

func (p *preferences) editChecked(topic string, change func(*profile) error) error {
	return p.modify(func(file *preferenceFile) error {
		cluster := file.Clusters[p.cluster]
		if cluster.Topics == nil {
			cluster.Topics = map[string]profile{}
		}
		v := cluster.Topics[topic]
		if err := change(&v); err != nil {
			return err
		}
		if v.Protobuf != nil {
			v.ProtobufForgotten = false
		}
		if err := v.validate(); err != nil {
			return err
		}
		cluster.Topics[topic] = v
		file.Clusters[p.cluster] = cluster
		return nil
	})
}

func (p *preferences) forgetSchema(topic string) error {
	return p.edit(topic, func(v *profile) {
		v.Protobuf = nil
		v.ProtobufForgotten = true
		if protoMode(v.Mode) {
			v.Mode = ""
		}
	})
}

func (p *preferences) saveJSONColors(off bool) error {
	return p.modify(func(file *preferenceFile) error {
		file.JSONColorsOff = off
		return nil
	})
}

func (p *preferences) saveTreeWrap(enabled bool) error {
	return p.modify(func(file *preferenceFile) error {
		file.TreeWrap = &enabled
		return nil
	})
}

var preferenceMu sync.Mutex

// Serialize the entire read/modify/rename across web tabs and TUI processes.
// Lock a stable sibling since the preferences file itself is replaced on save.
func (p *preferences) modify(change func(*preferenceFile) error) error {
	preferenceMu.Lock()
	defer preferenceMu.Unlock()
	if p.path == "" {
		return errors.New("missing inspector preferences path")
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(p.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	deadline := time.Now().Add(250 * time.Millisecond)
	for {
		err := tryLockPreferences(lock)
		if err == nil {
			break
		}
		if !errors.Is(err, preferenceLockBusy) || time.Now().After(deadline) {
			return fmt.Errorf("locking inspector preferences: %w", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	current := loadPreferences(p.path, p.cluster)
	if current.err != nil {
		return current.err
	}
	if err := change(&current.file); err != nil {
		return err
	}
	data, err := json.MarshalIndent(current.file, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > preferenceFileLimit {
		return errors.New("1 MiB inspector preference limit reached")
	}
	if err := atomicFile(current.path, data); err != nil {
		return err
	}
	current.exists = true
	*p = current
	return nil
}

func (u *ui) updateProfile(topic string, p profile, save string) {
	u.sessionProfiles[topic] = p
	if save == "" {
		return
	}
	if err := u.prefs.save(topic, p, save); err != nil {
		u.say("Saving preferences: " + err.Error())
	}
}

// Pick up changes from another client at the start of a read, never while
// scrolling records or editing a schema. Keep explicitly temporary choices.
func (u *ui) reloadInspectorPreferences() {
	if u.prefs.path == "" {
		return
	}
	fresh := loadPreferences(u.prefs.path, u.prefs.cluster)
	if fresh.err != nil {
		u.say(fresh.err.Error())
		return
	}
	u.prefs = fresh
	for topic, current := range u.sessionProfiles {
		next := fresh.topic(topic)
		if current.temporarySchema {
			next.Protobuf, next.Mode, next.temporarySchema = current.Protobuf, current.Mode, true
		}
		if reflect.DeepEqual(current.Protobuf, next.Protobuf) {
			next.schema, next.protoOverride = current.schema, current.protoOverride
		}
		if current.temporaryColumns {
			next.Columns, next.temporaryColumns = current.Columns, true
		}
		next.temporaryFormats, next.formatOverrides = current.temporaryFormats, current.formatOverrides
		if len(next.formatOverrides) != 0 {
			rules := make(map[string]string)
			maps.Copy(rules, next.FieldFormats)
			for key, id := range next.formatOverrides {
				if id == "" {
					delete(rules, key)
				} else {
					rules[key] = id
				}
			}
			next.FieldFormats = rules
		}
		u.sessionProfiles[topic] = next
	}
	if u.jsonColorsOff != fresh.file.JSONColorsOff {
		u.jsonColorsOff = fresh.file.JSONColorsOff
		if u.inspector != nil {
			u.inspector.applyJSONColors()
		}
	}
	if enabled := fresh.file.wrapEnabled(); u.treeWrap != enabled {
		u.setTreeWrap(enabled)
	}
}

func (u *ui) getSchema(ctx context.Context, p profile) (*loadedSchema, error) {
	if p.schema != nil {
		return p.schema, nil
	}
	if p.Protobuf == nil {
		return nil, errors.New("choose a local Protobuf schema and message type with u")
	}
	return loadSchema(ctx, *p.Protobuf)
}
