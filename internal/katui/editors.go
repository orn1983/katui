package katui

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (p *payloadPane) csvEditor(topic string) {
	u := p.u
	profile := u.profile(topic)
	form := tview.NewForm().SetItemPadding(0)
	names := tview.NewTextArea().SetLabel(buttonLabel("Names", "Alt+C")).SetText(strings.Join(profile.Columns, "\n"), true).SetSize(5, 0)
	form.AddFormItem(names)
	save := check(form, buttonLabel("Remember for this topic", "Alt+S"), !profile.temporaryColumns && len(u.prefs.saved(topic).Columns) > 0)
	preview := tview.NewTextView().SetScrollable(true).SetWrap(false)
	preview.SetBorder(true).SetTitle(" Pivot preview ")
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(form, 8, 0, true).AddItem(preview, 0, 1, false)
	d := u.dialog("CSV columns · "+topic, body, form)
	d.focusables = []tview.Primitive{form, preview}
	columns := func() []string {
		if names.GetText() == "" {
			return nil
		}
		cols := strings.Split(strings.ReplaceAll(names.GetText(), "\r\n", "\n"), "\n")
		for len(cols) > 0 && cols[len(cols)-1] == "" {
			cols = cols[:len(cols)-1]
		}
		return cols
	}
	var revision uint64
	render := func() {
		revision++
		generation := revision
		updated := profile
		updated.Columns = columns()
		if err := validateColumns(updated.Columns); err != nil {
			d.say(err.Error())
			return
		}
		var record *storedRecord
		for _, r := range p.records {
			if r.id.Topic == topic {
				record = r
				break
			}
		}
		if record == nil || record.value == nil || record.truncated() {
			preview.SetText("Select a complete CSV preview to see the column layout.")
			return
		}
		go func() {
			data, notices, err := parseCSV(context.Background(), string(record.value), updated, false, 5, maxPreviewOutput)
			pivot, _ := csvPivot(context.Background(), data, maxPreviewOutput)
			text := pivot + "\n" + strings.Join(notices, "\n")
			if err != nil {
				text = "CSV: " + err.Error()
			}
			u.post(func() {
				if !d.closed && revision == generation {
					preview.SetText(text)
				}
			})
		}()
	}
	names.SetChangedFunc(render)
	apply := func() {
		cols := columns()
		if err := validateColumns(cols); err != nil {
			d.say(err.Error())
			return
		}
		profile.Columns = cols
		profile.temporaryColumns = !save.IsChecked()
		what := ""
		if save.IsChecked() {
			what = "columns"
		}
		u.updateProfile(topic, profile, what)
		d.close()
		p.refresh()
	}
	d.button("Apply", "a", apply)
	d.button("Cancel", "Esc", d.close)
	d.keymap(func(e *tcell.EventKey) bool {
		switch alt(e) {
		case 'c':
			focusForm(u, form, 0)
		case 's':
			save.SetChecked(!save.IsChecked())
		default:
			return false
		}
		return true
	})
	render()
}

func lines(text string) []string {
	var result []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			result = append(result, line)
		}
	}
	return result
}
func (p *payloadPane) syncProtoType() {
	var schema *loadedSchema
	option, suffix := -1, " ▾"
	if protoMode(p.modeName) && p.profileTopic != "" {
		current := p.u.profile(p.profileTopic)
		if current.Protobuf != nil && current.schema != nil {
			schema = current.schema
			option = slices.Index(schema.names, current.protoOverride) + 1
			if option == 0 && len(p.records) == 1 {
				name, _ := schema.recordType(current, p.records[0].protoTypeHints)
				suffix = " · " + name[strings.LastIndexByte(name, '.')+1:] + suffix
			}
		}
	}
	if p.protoTypeSuffix != suffix {
		p.protoType.SetTextOptions("", "", "", suffix, "Choose type ▾")
		p.protoTypeSuffix = suffix
	}
	selected, _ := p.protoType.GetCurrentOption()
	if p.protoSchema == schema && selected == option {
		return
	}
	if p.protoType.HasFocus() {
		p.closeProtoTypes()
	}
	available := (p.protoSchema != nil) != (schema != nil)
	p.protoType.SetSelectedFunc(nil)
	if p.protoSchema != schema {
		var names []string
		if schema != nil {
			names = append([]string{"Auto"}, schema.names...)
		}
		p.protoType.SetOptions(names, nil)
	}
	p.protoSchema = schema
	p.protoType.SetCurrentOption(option).SetSelectedFunc(p.selectProtoType)
	if available {
		p.rebuildFormatBar()
		if p.dialog != nil {
			p.dialog.focusables = p.focusables()
		}
	}
}

func (p *payloadPane) selectProtoType(name string, option int) {
	current := p.u.profile(p.profileTopic)
	if current.Protobuf == nil || current.schema != p.protoSchema || option < 0 {
		return
	}
	if option == 0 {
		name = ""
	}
	if current.protoOverride != name {
		current.protoOverride = name
		p.u.updateProfile(p.profileTopic, current, "")
		p.refresh()
	}
	p.focusViewer()
}

func (p *payloadPane) sendProtoTypeKey(event *tcell.EventKey) {
	p.protoType.InputHandler()(event, func(w tview.Primitive) { p.u.app.SetFocus(w) })
}

func (p *payloadPane) closeProtoTypes() {
	if p.protoType.IsOpen() {
		// Clear the type-ahead prefix and restore the selected option on reopen.
		p.sendProtoTypeKey(tcell.NewEventKey(tcell.KeyCtrlU, 0, 0))
		p.sendProtoTypeKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
		if i, _ := p.protoType.GetCurrentOption(); i >= 0 {
			p.protoType.SetSelectedFunc(nil).SetCurrentOption(i).SetSelectedFunc(p.selectProtoType)
		}
	}
	p.focusViewer()
}

func (p *payloadPane) protoEditor(topic string) {
	p.protoEditorFromPath(topic, "")
}

func (p *payloadPane) protoEditorFromPath(topic, path string) {
	u := p.u
	current := u.profile(topic)
	if path != "" {
		config := protoProfile{Framing: "raw"}
		if current.Protobuf != nil {
			config = *current.Protobuf
		}
		config.Path = path
		current.Protobuf = &config
		current.schema = nil
	}
	u.chooseProtoSchema(topic, current, false, func(cfg protoProfile, schema *loadedSchema, save bool) {
		current.Protobuf = &cfg
		current.schema = schema
		current.temporarySchema = !save
		current.protoOverride = ""
		// Auto can be comparing records from several topics. Applying a schema
		// there must not copy one topic's display mode over another's.
		if !p.comparison && protoMode(p.modeName) {
			current.Mode = p.modeName
		} else if p.modeName != "auto" && !protoMode(current.Mode) {
			current.Mode = "proto-tree"
		}
		u.updateProfile(topic, current, "")
		if p.modeName != "auto" && !protoMode(p.modeName) {
			p.modeName = current.Mode
			if p.comparison {
				p.modeName = textMode(p.modeName)
			}
			p.rebuild()
		}
		p.refresh()
		if save {
			if err := u.prefs.edit(topic, func(saved *profile) {
				saved.Protobuf = current.Protobuf
				if p.modeName != "auto" || len(p.topics()) <= 1 {
					saved.Mode = current.Mode
				}
			}); err != nil {
				p.notice("Applied for this session only. " + err.Error())
			}
		}
	})
}

func (p *payloadPane) browseProtoSchema() bool {
	if p.metadataTab || p.previewHidden || len(p.records) == 0 {
		return false
	}
	p.chooseTopic(func(topic string) {
		var initial string
		if config := p.u.profile(topic).Protobuf; config != nil {
			initial = config.Path
		}
		p.u.fileBrowser(filePicker{initial: initial, title: "Choose schema file", accept: schemaExtension, preview: true},
			func(path string) { p.protoEditorFromPath(topic, path) })
	})
	return true
}

func (u *ui) chooseProtoSchema(topic string, profile profile, forProduce bool, use func(protoProfile, *loadedSchema, bool)) {
	current := protoProfile{Framing: "raw"}
	if profile.Protobuf != nil {
		current = *profile.Protobuf
	}
	form := tview.NewForm().SetItemPadding(0)
	path := field(form, buttonLabel("Schema path", "Alt+P"), current.Path)
	folders := tview.NewTextArea().SetLabel("Import folders (optional)").SetText(strings.Join(current.Include, "\n"), true).SetSize(4, 0)
	form.AddFormItem(folders)
	typeLabel := "Fallback type"
	if forProduce {
		typeLabel = "Message type"
	}
	types := dropdown(form, buttonLabel(typeLabel, "Alt+M"), nil, -1, nil)
	types.SetDisabled(true)
	var framing *tview.DropDown
	var save *tview.Checkbox
	if !forProduce {
		framing = dropdown(form, buttonLabel("Wire format", "Alt+F"), []string{"Raw", "Confluent prefix"}, indexOf([]string{"raw", "confluent"}, current.Framing), nil)
		save = check(form, buttonLabel("Remember for this topic", "Alt+S"), !profile.temporarySchema && u.prefs.saved(topic).Protobuf != nil)
	}
	d := u.dialog("Protobuf schema · "+topic, form, form)
	var schema *loadedSchema
	var generation uint64
	var cancel context.CancelFunc
	var applyButton, folderButton *tview.Button
	// tview advances the form on SetDisabled, even if a different field has
	// focus. The form restores this callback when the user focuses a field.
	setDisabled := func(item tview.FormItem, disabled bool) {
		if !item.HasFocus() {
			item.SetFinishedFunc(nil)
		}
		item.SetDisabled(disabled)
	}
	updateImports := func(name string) {
		name = strings.TrimSpace(name)
		descriptor := schemaExtension(name) && !strings.EqualFold(filepath.Ext(name), ".proto")
		if folders.GetDisabled() != descriptor {
			setDisabled(folders, descriptor)
		}
		folderButton.SetDisabled(descriptor)
		if descriptor {
			folders.SetPlaceholder("Descriptor sets bundle their imports.")
		} else {
			folders.SetPlaceholder("Katui searches beside the .proto file. For an import like common/types.proto elsewhere, add the folder containing common/. One folder per line.")
		}
	}
	showSchema := func(result *loadedSchema) {
		schema = result
		types.SetOptions(result.names, func(message string, _ int) { current.Message = message }).
			SetCurrentOption(indexOf(result.names, current.Message))
		setDisabled(types, false)
		applyButton.SetDisabled(false)
		d.say("Schema ready. Alt+M to choose " + strings.ToLower(typeLabel) + ", Alt+A to apply.")
	}
	settings := func() protoProfile {
		_, message := types.GetCurrentOption()
		cfg := protoProfile{Path: strings.TrimSpace(path.GetText()), Message: message, Framing: "raw"}
		if framing != nil {
			f, _ := framing.GetCurrentOption()
			cfg.Framing = []string{"raw", "confluent"}[f]
		}
		if !folders.GetDisabled() {
			cfg.Include = lines(folders.GetText())
		}
		return cfg
	}
	// Invalidate immediately, even while waiting for the user to finish typing.
	load := func(delay time.Duration) {
		generation++
		if cancel != nil {
			cancel()
			cancel = nil
		}
		if schema != nil {
			schema = nil
			types.SetOptions(nil, nil).SetCurrentOption(-1)
			setDisabled(types, true)
		}
		applyButton.SetDisabled(true)
		request := settings()
		if request.Path == "" {
			d.say("Choose a schema with Alt+B or enter its path. Message types load automatically.")
			return
		}
		sequence := generation
		ctx, stop := context.WithTimeout(u.ctx, 20*time.Second)
		d.say("Loading schema…")
		timer := time.AfterFunc(delay, func() {
			defer stop()
			result, err := loadSchema(ctx, request)
			u.post(func() {
				if d.closed || sequence != generation {
					return
				}
				cancel = nil
				if err != nil {
					d.say(err.Error())
					return
				}
				showSchema(result)
			})
		})
		cancel = func() {
			timer.Stop()
			stop()
		}
	}
	browse := func() {
		u.fileBrowser(filePicker{initial: path.GetText(), title: "Choose schema file", accept: schemaExtension, preview: true}, func(name string) {
			path.SetText(name)
			focusForm(u, form, 0)
			load(0)
		})
	}
	addFolder := func() {
		initial := filepath.Dir(expandHome(path.GetText()))
		u.fileBrowser(filePicker{initial: initial, title: "Choose import folder"}, func(name string) {
			f := lines(folders.GetText())
			if !containsString(f, name) {
				f = append(f, name)
				folders.SetText(strings.Join(f, "\n"), true)
			}
			focusForm(u, form, 1)
			load(0)
		})
	}
	apply := func() {
		if schema == nil {
			return
		}
		cfg := settings()
		if schema.messages[cfg.Message] == nil {
			d.say("Choose a loaded message type")
			return
		}
		if save != nil && save.IsChecked() {
			var err error
			cfg, err = cfg.absolutePaths()
			if err != nil {
				d.say("Cannot save the schema path. " + err.Error())
				return
			}
		}
		d.cancel()
		use(cfg, schema, save != nil && save.IsChecked())
	}
	d.cancel = func() {
		if cancel != nil {
			cancel()
		}
		d.close()
	}
	d.button("Browse", "Alt+B", browse)
	folderButton = d.button("Add folder", "Alt+I", addFolder)
	applyButton = d.button("Apply", "Alt+A", apply).SetDisabled(true)
	if save != nil && u.prefs.saved(topic).Protobuf != nil {
		var forget *tview.Button
		forget = d.button("Forget", "Alt+D", func() {
			active := u.profile(topic)
			if err := u.prefs.forgetSchema(topic); err != nil {
				d.say("Could not forget saved schema. " + err.Error())
				return
			}
			active.temporarySchema = true
			u.updateProfile(topic, active, "")
			save.SetChecked(false)
			forget.SetDisabled(true)
			d.say("Forgot the saved schema. Your current session is unchanged.")
		})
	}
	d.button("Cancel", "Esc", d.cancel)
	d.keymap(func(e *tcell.EventKey) bool {
		switch alt(e) {
		case 'p':
			focusForm(u, form, 0)
		case 'm':
			if schema != nil {
				focusForm(u, form, 2)
			}
		case 'f':
			if framing == nil {
				return false
			}
			focusForm(u, form, 3)
		case 's':
			if save == nil {
				return false
			}
			save.SetChecked(!save.IsChecked())
		default:
			return false
		}
		return true
	})
	const typingDelay = 250 * time.Millisecond
	path.SetChangedFunc(func(name string) {
		updateImports(name)
		load(typingDelay)
	})
	folders.SetChangedFunc(func() { load(typingDelay) })
	updateImports(current.Path)
	if profile.schema != nil {
		showSchema(profile.schema)
	} else {
		load(0)
	}
}

type fileEntry struct {
	name, path string
	directory  bool
	size       int64
	modified   time.Time
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if s == v {
			return true
		}
	}
	return false
}

type filePicker struct {
	initial, title string
	accept         func(string) bool // nil selects folders
	preview        bool
}

func (u *ui) fileBrowser(picker filePicker, pick func(string)) {
	folderMode := picker.accept == nil
	path := tview.NewInputField().SetLabel(buttonLabel("Path", "Alt+P") + " ")
	filter := tview.NewInputField().SetLabel(buttonLabel("Filter", "/") + " ")
	table := newRowTable(1)
	table.SetBorder(true).SetTitle(" " + buttonLabel("Files", "Alt+B") + " ")
	preview := tview.NewTextView().SetScrollable(true)
	body := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(path, 1, 0, false).AddItem(filter, 1, 0, false).AddItem(table, 0, 1, true).AddItem(preview, 2, 0, false)
	d := u.dialog(picker.title, body, table)
	d.focusables = []tview.Primitive{path, filter, table, preview}
	var here string
	var entries, visible []fileEntry
	hidden := false
	var generation, selectionGeneration uint64
	chosen := func() fileEntry {
		row, _ := table.GetSelection()
		if row > 0 && row <= len(visible) {
			return visible[row-1]
		}
		return fileEntry{}
	}
	redraw := func() {
		name := chosen().name
		query := filter.GetText()
		visible = nil
		table.Clear().SetCell(0, 0, tableCell("Name", 33).SetSelectable(false)).SetCell(0, 1, tableCell("Size", 14).SetSelectable(false)).SetCell(0, 2, tableCell("Modified", 16).SetSelectable(false))
		selected := 1
		for _, entry := range entries {
			if entry.name != ".." && ((!hidden && strings.HasPrefix(entry.name, ".")) || !has(entry.name, query)) {
				continue
			}
			visible = append(visible, entry)
			i := len(visible)
			label := entry.name
			size := "—"
			if entry.directory {
				label += "/"
			} else {
				size = binarySize(ptr(entry.size))
			}
			table.SetCell(i, 0, tableCell(label, 33)).SetCell(i, 1, tableCell(size, 14)).SetCell(i, 2, tableCell(clock(entry.modified), 16))
			if entry.name == name {
				selected = i
			}
		}
		switch {
		case len(visible) == 0:
			selected = 0
		case query != "" && selected == 1 && len(visible) > 1 && visible[0].name == "..":
			selected = 2 // The parent stays visible above the actual matches.
		}
		table.SetSelectable(len(visible) > 0, false).Select(selected, 0)
	}
	openPath := func(name string, chooseDirectory bool) {
		generation++
		selectionGeneration++
		sequence := generation
		if name == "" {
			name, _ = os.UserHomeDir()
		}
		name = expandHome(name)
		if here != "" && !filepath.IsAbs(name) {
			name = filepath.Join(here, name)
		}
		d.say("Opening " + name + "…")
		go func() {
			absolute, err := filepath.Abs(name)
			var items []fileEntry
			var selectFile string
			if err == nil {
				info, e := os.Stat(absolute)
				if e != nil {
					err = e
				} else if !info.IsDir() {
					if folderMode || !info.Mode().IsRegular() || !picker.accept(absolute) {
						err = fmt.Errorf("unsupported target %s", absolute)
					} else {
						selectFile = filepath.Base(absolute)
						absolute = filepath.Dir(absolute)
					}
				}
			}
			if err == nil && !chooseDirectory {
				var directory *os.File
				directory, err = os.Open(absolute)
				if err == nil {
					var files []os.DirEntry
					files, err = directory.ReadDir(10001)
					_ = directory.Close()
					if err == io.EOF {
						err = nil
					}
					if len(files) > 10000 {
						err = fmt.Errorf("%s has over 10,000 entries", absolute)
					}
					if err == nil {
						for _, entry := range files {
							data, e := entry.Info()
							if entry.Type()&os.ModeSymlink != 0 {
								data, e = os.Stat(filepath.Join(absolute, entry.Name()))
							}
							if e != nil || !data.IsDir() && (folderMode || !data.Mode().IsRegular() || !picker.accept(entry.Name())) {
								continue
							}
							items = append(items, fileEntry{entry.Name(), filepath.Join(absolute, entry.Name()), data.IsDir(), data.Size(), data.ModTime()})
						}
						sort.Slice(items, func(i, j int) bool {
							if items[i].directory != items[j].directory {
								return items[i].directory
							}
							a, b := strings.ToLower(items[i].name), strings.ToLower(items[j].name)
							if a == b {
								return items[i].name < items[j].name
							}
							return a < b
						})
						if parent := filepath.Dir(absolute); parent != absolute {
							items = append([]fileEntry{{name: "..", path: parent, directory: true}}, items...)
						}
					}
				}
			}
			u.postDialogUpdate(func() {
				if d.closed || generation != sequence {
					return
				}
				if err != nil {
					d.say(err.Error())
					return
				}
				if chooseDirectory {
					d.close()
					pick(absolute)
					return
				}
				here = absolute
				entries = items
				path.SetText(absolute)
				filter.SetText("")
				preview.SetText("")
				redraw()
				for i, item := range visible {
					if item.name == selectFile {
						table.Select(i+1, 0)
						break
					}
				}
				d.say(fmt.Sprintf("%d entries", len(entries)))
				u.app.SetFocus(table)
			})
		}()
	}
	browse := func(name string) { openPath(name, false) }
	open := func() {
		if path.HasFocus() && path.GetText() != here {
			browse(path.GetText())
			return
		}
		entry := chosen()
		if entry.path == "" {
			return
		}
		if entry.directory {
			browse(entry.path)
			return
		}
		d.close()
		pick(entry.path)
	}
	table.SetSelectedFunc(func(int, int) { open() })
	table.SetSelectionChangedFunc(func(int, int) {
		entry := chosen()
		selectionGeneration++
		sequence := selectionGeneration
		preview.SetText(safe(entry.path, false))
		if !picker.preview || entry.path == "" || entry.directory || !strings.EqualFold(filepath.Ext(entry.path), ".proto") {
			return
		}
		go func() {
			f, err := os.Open(entry.path)
			var text string
			if err == nil {
				raw, e := io.ReadAll(io.LimitReader(f, 4096))
				_ = f.Close()
				err = e
				text = safe(string(raw), true)
			}
			if err != nil {
				text = err.Error()
			}
			u.post(func() {
				if !d.closed && selectionGeneration == sequence {
					preview.SetText(text)
				}
			})
		}()
	})
	table.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(e, table, nil) })
	path.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			browse(path.GetText())
		}
	})
	filter.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			u.app.SetFocus(table)
		}
	})
	filter.SetChangedFunc(func(string) { redraw() })
	chooseFolder := func() {
		if name := path.GetText(); name != here {
			if name == "" {
				d.say("Enter a folder path")
				return
			}
			openPath(name, true)
			return
		}
		selected := chosen()
		target := here
		if !path.HasFocus() && selected.directory && selected.name != ".." {
			target = selected.path
		}
		if target != "" {
			d.close()
			pick(target)
		}
	}
	home := func() { name, _ := os.UserHomeDir(); browse(name) }
	up := func() {
		if here != "" {
			browse(filepath.Dir(here))
		}
	}
	toggleHidden := func() {
		hidden = !hidden
		redraw()
		d.say(fmt.Sprintf("Show hidden files %t", hidden))
	}
	d.button("Open", "Alt+O", open)
	if folderMode {
		d.button("Choose", "Alt+S", chooseFolder)
	}
	d.button("Up", "Alt+U", up)
	d.button("Home", "Alt+H", home)
	d.button("Hidden", "Alt+.", toggleHidden)
	d.button("Back", "Esc", d.close)
	d.keymap(func(e *tcell.EventKey) bool {
		if table.HasFocus() && (e.Key() == tcell.KeyBackspace || e.Key() == tcell.KeyBackspace2) {
			up()
			return true
		}
		if shortcutRune(e) == '/' && !isEditing(u.app.GetFocus()) {
			u.app.SetFocus(filter)
			return true
		}
		switch alt(e) {
		case 'p':
			u.app.SetFocus(path)
		case 'b':
			u.app.SetFocus(table)
		default:
			return false
		}
		return true
	})
	browse(picker.initial)
}
