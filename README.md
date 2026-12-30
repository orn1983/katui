# katui

katui is a terminal UI for Apache Kafka. The separate [Web preview](#web-preview)
provides a browser interface.

## Features

- **Manage connections.** Save broker addresses in cluster profiles and switch between them. Connect with TLS, client certificates, or SASL authentication.
- **Monitor topics and groups.** Check replica health, disk usage, per-partition lag, throughput history, and catch-up estimates.
- **Read records.** Follow live messages or start at a timestamp or offset. Search, compare, copy, and export records.
- **Produce records.** Send text or Protobuf with an optional key and headers. Choose a partition or let the producer route it.
- **Inspect payloads.** Explore JSON, XML and Protobuf as formatted text or trees. View CSV as a table or pivot.
- **Administer Kafka.** Manage topics, ACLs, and SCRAM credentials, set retention in human-readable units, reset group offsets, and request rebalances. Review changes before applying them.

![katui’s Topics view shows partition counts, message rates, and disk usage. The yellow row flags a partition missing one in-sync replica.](docs/screenshots/topics.png)

## Build and install

Download a [release](https://github.com/orn1983/katui/releases/latest) for Linux, macOS (`darwin`) or Windows. Each AMD64 or ARM64 archive contains both `katui` and `katui-web`. Use `SHA256SUMS` to verify the archive and `--version` to check either executable.

With Go 1.26.11 or newer, run `make` to build both `./bin/katui` and `./bin/katui-web`. Use `make tui` or `make web` to build just one. `make install` installs both executables in `$HOME/.local/bin`. Add that directory to your `PATH` if needed. Set `PREFIX` or `BINDIR` to install elsewhere.

Run `make portable` (alias for `make linux-portable`) to build a static Linux AMD64 executable at `bin/katui-linux-amd64`.

## Connect

Run `katui` without connection flags to open **Connect to Kafka** when you have no saved profiles. With one saved profile, katui opens that cluster directly and prompts for its session password if needed. With several, the picker highlights the last profile that connected successfully. Press Enter to reconnect or `4` to open Clusters from a connected workspace.

Press Alt+C to connect from the connection editor or password prompt. **Save profile** stores your settings in `$XDG_CONFIG_HOME/katui/connections.json` (default `~/.config/katui/connections.json`). For a SASL password entered in the editor, katui prompts again on reconnect unless you select **Remember password**, which stores the password unencrypted in that file. A profile that uses a client JSON file saves the path to that file.

![The cluster picker shows aligned Cluster and Brokers columns with green broker addresses. Parcel Lab is marked current, and Parcel Staging is highlighted for selection.](docs/screenshots/cluster-picker.png)

To reuse a Kafka `.properties` file, choose **Import Kafka properties…** (Alt+I) in **Connect to Kafka**. Pick the file, review the populated form, and choose **Connect**. If the file omits `bootstrap.servers`, katui keeps the brokers already in the form. You can enter them there too. Importing leaves **Remember password** off.

```sh
katui -b broker.example.net:9092
katui --cluster staging -g billing -t orders
katui --cluster staging --once -t orders -p 1
```

Use `--once` for a JSON snapshot and supply `-b` or `--cluster`. For a profile that prompts for its password, supply `--client-config` with the connection credentials. Pass `-g` for group offsets or `-t` for topic offsets. With neither flag, katui lists consumer groups. Use `--help` for all options.

<details>
<summary>TLS, SASL, and supported connection files</summary>

katui supports TLS with optional client certificates, SCRAM-SHA-256, SCRAM-SHA-512, and PLAIN over TLS. Imported PEM truststores use only the supplied CA file.

In the connection editor, focus a file field and press Alt+B to browse. Use Alt+T for the CA certificate, Alt+E for the client certificate, Alt+K for the private key, or Alt+J for the client config JSON field. Enable **Trust only this CA file** (Alt+O) to use the specified CA as the sole trust source. In JSON, set `"ca_file_only": true` with `ca_file`.

To bypass certificate trust and hostname checks for a cluster you trust, edit its connection, select **TLS** or **SASL + TLS**, and enable **Skip TLS verification** (Alt+F). TLS still encrypts the connection. CA settings apply when verification is enabled. Save the profile to reuse the setting. The connected header shows **TLS verification off**.

The importer accepts connection settings such as `security.protocol`, file-based PEM truststores and keystores, and SCRAM or PLAIN credentials from a simple `sasl.jaas.config`. For a PEM store, set `ssl.truststore.type=PEM` or `ssl.keystore.type=PEM` and the corresponding `.location`. Relative paths start in the properties file’s directory. Import stops on unsupported keys or store types, including JKS and PKCS#12.

For a JSON connection file, pass `--client-config path/to/client.json`.

```json
{
  "tls": true,
  "ca_file": "/path/to/ca.pem",
  "sasl": {
    "mechanism": "SCRAM-SHA-512",
    "username": "username",
    "password": "password"
  }
}
```

Omit fields you do not use. By default, a native JSON configuration adds `ca_file` to the system trust roots. Set `"insecure_skip_verify": true` to use TLS with verification disabled. For mutual TLS, set both `cert_file` and `key_file`. Use `--size-client-config` for separate disk-query credentials. Your machine must be able to reach the advertised broker addresses as well as the bootstrap address.

</details>

## Use

Press `1` for Topics, `2` for Consumer Groups, `3` for Messages, `4` for Clusters, `5` for ACLs, and `6` for SCRAM Users. Use `/` to search, Enter to open, Esc to go back, and Tab to move focus. Press `?` for commands and `?` again for keyboard shortcuts. In Clusters, Enter or `c` connects, `e` edits a profile, and `n` starts a new connection. Esc returns to the previous workspace. Switching clusters ends the current record reader.

Use the numbered keys from the ACLs and SCRAM Users lists to switch directly to another tab. Press Enter or Esc to leave the filter field first.

Press `q` to quit with confirmation or Ctrl+C to interrupt and exit.

Press `y` to copy the full topic or consumer group name, or `Alt+Y` in Manage and Review. To copy any visible text, press `F2`, drag to select, and use your terminal’s Copy shortcut. Press `F2` again to restore mouse controls. Your terminal’s Paste shortcut works in text fields in either mode.

### Troubleshoot topic visibility

Kafka can omit topics from the list when your Kafka identity lacks the Topic `Describe` permission. If Topics shows **No topics visible**, check that you are on the intended cluster. To check access to a known topic, run `katui --cluster staging --once -t orders` with your cluster and topic names. If Kafka denies the request, check the Topic `Describe` ACL for that identity. If katui reports **Only internal topics are visible**, press `h` to show them.

### Check topic replication

**ISR/Replicas** totals in-sync replicas across a topic. **Affected P** counts partitions missing a replica or leader. Yellow means one replica is missing on at least one partition. Red means a partition has no leader, no in-sync replica, or at least two missing replicas. Open the topic to see which partition needs attention. A `?` marks incomplete metadata, `≥` gives a lower bound on affected partitions, and `stale` marks the last known observation.

### Create a topic

From Topics, press `n` and enter a name. Katui pre-fills one partition and one replica. Unspecified settings inherit the broker defaults.

For an override, press Alt+O then `n`. Search common settings with Alt+F, move to the list with Alt+B and press Enter to select. Alt+K lets you type a custom key. Type a value or pick an example with Alt+E. Press Alt+S to save the override, then Esc to return to **Create topic**.

Press Alt+R to validate with Kafka and review the cluster, name, partition count, replica count, and overrides. Esc returns to the draft. Press Alt+A on the review to create the topic.

### Configure topic retention

From Topics, press `a` and choose **Configure topic**. Press Alt+B, select `retention.ms`, then press Enter. Enter `2w` to set the draft value to 1,209,600,000 milliseconds. **Current raw** shows the value from Kafka, and an arrow in **Display** marks the edit. You can also enter `90s`, `1h30m`, `1.2d`, or `6.5w`. Use `m` for minutes and `mo` for fixed 30-day months.

For `.bytes` settings, both clients accept exact byte counts or sizes such as `1.5GiB` (1,610,612,736 bytes) and `100MB` (100,000,000 bytes). The preview shows the exact value. Kafka validates settings during review.

You can edit several settings before pressing Alt+R to review them together. In the review, press Esc to return to your edits, or type the topic name and press Alt+A to apply. Press Esc in the editor to discard the draft.

![The parcel.archive topic has a retention.ms value of 604800000 milliseconds and an edit of 2w (1209600000 milliseconds).](docs/screenshots/topic-settings.png)

From Topics, `d` opens deletion for the selected topic. Press Alt+R to review, type the topic name exactly, then press Alt+A to delete it. Katui checks Kafka for confirmation. If you go back with Esc, the topic row stays red and shows **Deleting** until Kafka metadata confirms removal.

From Consumer Groups, `a` opens offset resets, group deletion, and rebalances. The group must be empty before you reset its offsets or delete it. Rebalancing removes the current members of a classic consumer group so they can rejoin. Press Alt+R to review group changes, type the exact group name, and press Alt+A to apply. If a write times out or partially succeeds, check the resulting state before reviewing again.

### Reset consumer group offsets

Highlight a group to see each partition’s committed offset. Tab focuses the offsets pane for scrolling. The group’s partition list also includes a **Committed** column.

Press `a` to manage the group. The reset picker displays each partition’s committed offset from Kafka. Use Alt+P to focus the list, Space to toggle a partition, Alt+A to select all, or Alt+N to clear the selection. Use Alt+M to choose a reset mode and Alt+V to edit its value.

**Relative offset** adds a signed change to each selected partition’s committed offset. For example, `-100` moves each partition back 100 offsets and `+50` advances each by 50. Alt+R shows the exact current and proposed offsets. Each target must be between the retained start and log end.

<details>
<summary>Editing and confirming changes</summary>

In **Configure topic**, Alt+F filters the settings list and Alt+B focuses the results. While editing a setting, Alt+D toggles **Use broker default**. A displayed `≈` indicates rounding. Review shows the exact value sent to Kafka.

Review and Apply check the cluster identity and the state of the target. If either has changed since review, open a fresh review before applying.

</details>

### Manage Kafka ACLs

Press `5` to open **Kafka ACLs** for the connected cluster. Use `/` to filter the list or `r` to reload it. Press `n` to create a binding, Enter or `e` to edit the selected binding, or `d` to review its deletion.

![Kafka ACLs lists principals, resource patterns, and operations with green ALLOW and red DENY permissions.](docs/screenshots/acls.png)

A binding matches a Kafka principal such as `User:parcel-reader`, a host IP or `*`, a resource type and name, an operation, and an `ALLOW` or `DENY` permission. Use `LITERAL` for an exact resource name, literal `*` for all names of that resource type, or `PREFIXED` for a name prefix. Use `LITERAL` and `kafka-cluster` for a Cluster binding.

Press Alt+R to review a new or edited binding. Type `CREATE ACL`, `REPLACE ACL`, or `DELETE ACL` as shown, then press Alt+A. katui rechecks the cluster and the exact bindings before writing. Replacement adds the new binding first and then removes the original. If removal fails, both bindings can remain. Reload the list before trying again.

The broker needs an authorizer. Your Kafka identity needs Cluster `Describe` to list and review ACLs and Cluster `Alter` to apply changes. [Apache Kafka ACL documentation](https://kafka.apache.org/43/security/authorization-and-acls/#operations-and-resources-on-protocols)

### Manage SCRAM credentials

Press `6` to open **SCRAM Users**. Each row shows one username, mechanism, and iteration count. Use `/` to filter by username or mechanism or `r` to refresh the list.

![SCRAM Users lists the SHA-256 and SHA-512 credentials for parcel-dispatch as separate rows.](docs/screenshots/scram-users.png)

Press `n` to add a credential, Enter or `e` to rotate the selected password, or `d` to review revoking the selected mechanism. Adding and rotating require TLS. New credentials use 8,192 iterations and default to SCRAM-SHA-512. Choose SCRAM-SHA-256 with Alt+M. Rotation keeps the selected credential’s iteration count.

For a password change, use Alt+P to enter the masked password, Alt+C to repeat it, and Alt+R to review. The review shows the username and mechanism, along with the iteration count. Type the exact username, then press Alt+A. Kafka treats an add as an upsert. If another administrator adds the same username and mechanism after review, your write can replace that password.

SCRAM credentials provide a Kafka login. Grant that login access in **Kafka ACLs**. Under Kafka’s default principal mapping, `parcel-reader` signs in as `User:parcel-reader`. Rotation and revocation affect the selected mechanism and leave ACL bindings in place. If you rotate a credential used by a saved connection, update that profile’s password before reconnecting.

Your Kafka identity needs Cluster `Describe` to list and review credentials and Cluster `Alter` to apply changes. [Apache Kafka SCRAM documentation](https://kafka.apache.org/43/security/authentication-using-sasl/#authentication-using-saslscram)

The optional Bash helper `./scripts/kafka-add-user` prompts for a username and sets its SCRAM password. It needs an existing admin client `.properties` file and Kafka’s `kafka-configs.sh` or `kafka-configs` tool. Run `./scripts/kafka-add-user --help` for overrides. Leave the password blank to generate one with OpenSSL. The helper prints the generated password after Kafka accepts it.

### Monitor consumer rates

Open a consumer group, then a partition, to see its lag, owner, consumption rate, and catch-up ETA. katui samples opened groups every five seconds by default, including while you browse elsewhere. Set `-i` to change the interval. The chart keeps 90 samples and scales its vertical axis in messages per second to the visible peak. A heavy mark on its bottom border is a measured zero. A blank column with an ordinary border means the sample is missing. If the committed offset or log end moves backward, katui increments **Offset discontinuities** and resets the lag baseline. Only a lower committed offset restarts the consumption chart. Switching clusters or quitting ends background sampling.

![katui displays new consumption samples, falling lag, and the catch-up estimate for partition 2 of parcel.events.](docs/screenshots/consumer-lag.gif)

[Static consumer lag screenshot](docs/screenshots/consumer-lag.png).

### Inspect, copy, and export payloads

From a topic or partition, press `c` to open Consume. Use `a` for all partitions, `n` for none, or Space to toggle one. For a new reader, katui starts 100 offsets back per selected partition and stops after 1,000 matching records or the captured log end. Press Alt+C to start.

Use Alt+S to focus **Start**, then Enter to open the list. Use Up/Down or `k`/`j` to highlight **Live/end**, **Recent offsets**, **Retained beginning**, **Timestamp**, or **Exact offset**. Press Enter to select or Esc to keep your previous choice.

**Live/end** waits for new arrivals automatically. For other start positions, turn on **Keep following** to continue reading after reaching the captured log end. The reader fetches records without joining a consumer group or committing offsets.

The exact offset must fall between the retained start and log end of every selected partition. Select a single partition to look up a specific record. Exact offsets are inclusive. If the offset falls in a gap, reading starts at the next available record.

The demo uses a previously configured Protobuf schema. It sets the **Value filter** to `Harbor depot` before starting, buffers five of eight records, then searches for `PKG-1043` to inspect one parcel.

![katui filters incoming payloads for Harbor depot, searches buffered records for parcel PKG-1043, and selects ParcelAudit or ParcelDispatch from each record’s header. The Type dropdown demonstrates a manual override and a return to Auto before the route is expanded in the color-coded tree.](docs/screenshots/record-inspector.gif)

[Static JSON inspector screenshot](docs/screenshots/record-inspector.png).

- **Browse.** Use `i` to switch between records and inspector, `z` to zoom the focused pane, and `f` to follow the newest record. Space checks records in the list, `a` checks all visible records up to the selection limit, and `n` clears the selection.
- **Compare.** Press `w` to compare checked records side by side. With three or more, `f` pins or unpins the left record while `n` / `p` page through the others. Press `i` to switch sides, `1` / `2` for payloads or metadata, `z` to view all checked records, or `/` to search them. Narrow terminals stack the two panes.
- **Decode.** Press `m` for Auto, Raw, JSON, XML, CSV or Protobuf. XML supports UTF-8 documents without DTDs or custom entities. For CSV, use `d` for delimiters, `o` for columns and Alt+H for the header row.
- **Auto.** Both clients check each record for a matching Protobuf type header, then JSON or XML, then the configured Protobuf fallback. Protobuf detection needs a loaded schema. The fallback must decode a known field. Other records show as text or Base64.
- **Colors.** Press comma (`,`) to toggle colors in trees and formatted JSON or Protobuf. The **Toggle color** label appears in multiple colors when enabled and in gray when disabled. The setting is saved across topics and clusters.
- **Tree controls.** In both clients, expand or collapse **Children** (`o`/`O`) one level, the selected **Subtree** (`r`/`R`) recursively, or **All** (`+`/`-`). On a leaf, Children and Subtree act on its parent. Web shortcuts require TUI shortcuts to be enabled.
- **Word wrap.** Press Shift+W in a Protobuf, JSON or XML tree to wrap long fields and the selected node’s preview. Use Page Up/Down to read a field taller than the pane. Wrapping leaves copied text unchanged.
- **Search and copy.** In the inspector, `/` opens fullscreen search. Use `n` and `p` for matches. Use `g` to copy the complete raw text, `.` for the rendered view, or `s` to save the retained value, including binary data. In a tree, use Up/Down or `k`/`j` to select a node.

![The terminal compares the same parcel at acceptance and delivery, with the earlier record pinned on the left.](docs/screenshots/record-comparison.png)

### Load a Protobuf schema

![Selecting parcel-events.proto loads its message types. The user chooses ParcelDispatch as the fallback, remembers it for this topic and inspects the route and stops as JSON.](docs/screenshots/protobuf-schema.gif)

Press Alt+B to browse for a local `.proto` or descriptor set, or `u` to open the schema editor. Selecting a file or changing import folders reloads the message types. Use Alt+M to choose the fallback type and Alt+A to apply.

In an explicit Protobuf view, **Type → Auto** uses a header value that exactly matches a fully qualified message name. Missing or conflicting matches use the fallback type. Press `T` to override the type for this session.

An import folder is optional. katui searches beside the selected `.proto` and supplies the standard Protobuf imports. If `import "common/types.proto"` points to `/schemas/common/types.proto`, use Alt+I to add `/schemas`. A descriptor set must already include its dependencies.

In both clients, **Protobuf tree** displays integers without quotes, strings in quotes and enums by name. Binary fields default to Base64. Select a `bytes` field and press Enter or `F` to preview compatible formats including IPv4/IPv6, MAC, UUID, hexadecimal and UTF-8. Choose one for this field. If katui suggests a format, press `a` to toggle it for matching fields on the topic. In the picker, `.` copies the preview and `g` copies the original Base64.

The field picker saves your choice by cluster, topic, message type and field number. Press `s` to uncheck **Remember for this topic** for a temporary change. Both sides of a comparison use these formats. Loading a schema keeps **Auto** active if selected. **Protobuf JSON** keeps standard Base64 and quoted 64-bit integers.

<details>
<summary>Large payloads, selection, and local storage</summary>

The split inspector previews the first 64 KiB by default. Press `i`, then `z` to open one record in Fullscreen, or Shift+L to toggle **Autoload large messages** for this topic. Local Web and the terminal share this preference.

Fullscreen lets you search the entire tree, including collapsed branches. Fullscreen and autoload start with an 8 MiB structured-input budget and a 32 MiB rendered-output budget. To exceed either limit, press Alt+L and Enter in Fullscreen. Use `--structured-input-mib` and `--rendered-output-mib` to change the initial budgets. CSV displays up to 50,000 rows and 256 columns.

Use `--payload-storage-mib` to change the 128 MiB temporary storage quota. **Preview only** identifies a record whose complete value could not be retained. For text selection, drag with the mouse or press Space for Cursor mode, then `v` and the arrows to extend a selection. Press `y` to copy the selected text. When using the terminal clipboard over SSH, use `s` to save values larger than 64 KiB.

Alt+Left/Right pans eight columns. Ctrl+Left/Right pans half a viewport. In Cursor mode, `0` and `$` jump to the beginning and end of a line. Selecting text pins the current record while new messages arrive. Press `f` to follow again.

Saved profiles and inspector preferences live in `$XDG_CONFIG_HOME/katui/` (default `~/.config/katui/`). Use `--inspector-config` to choose another inspector settings file. Cached group snapshots live in `$XDG_CACHE_HOME/katui/` (default `~/.cache/katui/`). Use `--no-cache` to disable them. katui also disables caching when the connection uses an inline security configuration, a client JSON file, or a separate disk-query configuration.

</details>

### Produce a message

From a topic or partition, press `p`. Type or paste a multiline UTF-8 value and optionally enter a key. Leave **Partition** blank for automatic routing. Alt+H opens the headers editor, which preserves header order and repeated keys. An empty text value sends a zero-byte record.

To produce Protobuf, press Alt+U, browse for a schema with Alt+B, select the message type, and apply it. The schema’s fields appear with empty values. Press `e` or click a value to edit it in place. Enter saves, Tab saves and moves to the next editable field, and Esc cancels the edit. From the field list, Enter opens the full editor or a nested message, list, or map. Alt+S saves from the full field editor. Press `n` to add entries inside a list or map and `d` to omit a field or remove an entry. Katui validates the completed message and sends binary Protobuf.

Press Alt+A to send one record. Alt+R opens an optional review with the same Send shortcut. After Kafka acknowledges the write, Katui returns to the topic’s partition list and displays the partition and offset. If delivery is unconfirmed, check the destination before sending again.

JSON Schema support for composing and validating JSON records is planned.

## Verification

```sh
go test -race ./...
go vet ./...
govulncheck ./...
```

To include broker integration tests, set `KATUI_TEST_BROKER` to a disposable Kafka broker. These tests create, configure, and delete topics, produce records, and change consumer groups and offsets.

## Web preview

```sh
make web
./bin/katui-web
```

Open [Katui in your browser](http://127.0.0.1:8080). By default it reads the
terminal client's saved clusters from `~/.config/katui/connections.json`
(or `$XDG_CONFIG_HOME/katui/connections.json`). One usable profile opens
directly. With several, the picker and the TUI share the last successful
selection in `last-cluster.json`. Press Enter to connect. Automatic
discovery is limited to loopback without additional allowed hosts.

Local Katui Web and the terminal share `inspectors.json` alongside `connections.json`.
This includes the selected view, saved Protobuf schemas and field formats, CSV
columns, delimiter, header row and the color toggle. Both accept
`--inspector-config PATH`. Start a new read in the terminal or reopen the topic
in the browser to pick up changes. On first use, open a topic in the same
browser and at the same address to import its older browser-only settings.

Use `--cluster NAME` to open just one profile, or `-b broker.example.net:9092`
if you have no saved profiles. For a profile that prompts for a password, use
`--cluster NAME --client-config /path/to/client.json`. Credentials stay in
the Go process. For a local demo, start
`go run ./internal/webdemo` in another terminal and use `-b 127.0.0.1:19092`.
The demo includes a [Protobuf schema](internal/webdemo/shipment.proto).

For a shared instance, use [OpenID Connect or Kafka-only sign-in](docs/web-sign-in.md).
Visitors can enter Kafka credentials, import profiles once or link a local
`connections.json` in supported browsers. Saving an encrypted profile is optional.

**Topics** shows replica health, estimated retained messages, disk usage across
replicas, incoming records per second and consumer assignments. **Last observed**
is when Katui last saw an offset advance. **Consumer Groups** shows total lag,
consumption rate and the minimum and maximum lag for active (assigned) and idle
(unassigned) partitions. Sort by **Highest partition lag** to find a single
partition falling behind. Hover over compact counts for exact values.

Click a partition row to update its chart. **Zoom** expands the chart and
partition table. In Consumer Groups it also shows ownership and the initial
lag. **Caught up** measures the percentage of that lag cleared since observation
began. A negative value means the backlog grew. The ETA needs 60 seconds of
samples and uses the net decline in lag, including new arrivals.

Tabs sharing a connection use one sampler. While Topics is open, Katui batches
offsets for all topics every 5 seconds and checks replica sizes every 30 seconds.
Rates need two samples. Topic charts use up to 90 rate samples from the overview,
including those collected before you opened the topic. The **Avg60/s** column
shows the average incoming rate over up to 60 seconds.
The full group list refreshes every 5 seconds in Consumer
Groups and every 15 seconds in Topics. Opened groups keep updating every 5 seconds
when you switch views. Metadata refreshes every 30 seconds. After the last tab
disconnects, Katui clears rate history and stops polling automatically discovered
profiles. Explicitly configured connections keep checking metadata for readiness.

### Web shortcuts

**TUI shortcuts** work in every theme. Choose **katui** for a compact
monospace layout with key hints beside the controls. Press `?` for commands
in the current workspace and `?` again for the keyboard reference.

- Use `1`–`6` to switch workspaces, `/` to search, and `j`/`k` or the arrow
  keys to move. In Topics, `g` shows consumer groups and `a` opens **Show info**
  for topic settings and replica assignments, including in read-only mode.
  With admin access, choose **Edit** beside a setting to change it or restore
  the broker default. In **Create topic**, search by name, description or
  example value, or enter a custom key. Click an example to fill the draft.
- On a topic, `c` opens **Consume** with all partitions selected the first time.
  It remembers the last selection you started for that topic in this tab.
  Opening **Messages** for an idle topic with no records opens **Consume** too.
  **Start tail** reads only the selected tail partition.
- Open a topic or group with Enter, then Tab to its partitions. Press `z` to
  zoom or restore the details and `c` to consume from the highlighted partition.
- In Consume, use `a` for all partitions, `n` for none, and Space to toggle
  one. In a field, use `Alt+A` or `Alt+N`. Press `Alt+C` to start reading.
- In the record list, `/` filters buffered records. Press Enter on a record
  to focus the inspector, then `/` to search the payload. Press Enter to
  return to the payload and use `n` / `N` to move between matches.
  Use `z` to zoom and `b` to return to records.
- In the record list, Space checks one record, `a` checks all visible records,
  and `n` clears the checks. Press `w` to compare, Left / Right to page through
  pairs, and `1` / `2` for **Payloads** or **Headers & metadata**.
  With three or more records, `f` pins or unpins the left record.

### Protobuf in the browser

In Messages, press `u` or click **Protobuf schema…** in **Auto** or a
Protobuf view. This works before starting a reader. Katui automatically
sends the selected files, pasted schema and any schema files in the import
folder to the web server for parsing. Changing the root file or import folder
refreshes the message types. Choose the fallback type with Alt+M and the wire
format with Alt+F, then apply with Alt+A. In the producer, Alt+M chooses the
message type to encode.

In the schema editor, **Remember for this topic** (Alt+S) saves the schema,
fallback type and framing. Local uploads become a compiled descriptor with
imports in `schemas/` beside `inspectors.json`. Reimport to pick up file changes.
Schemas selected in the terminal keep their original file paths.
**Forget saved schema** removes the topic's saved reference and leaves
local files intact.

Use **Auto** for mixed formats. In a Protobuf view, press `T` to override the
message type. Comparisons decode each side independently.

### Differences from the terminal client

- **Write access.** The web app starts read-only. Pass
  `--enable-produce` for reviewed sends or `--enable-admin` for admin writes.
  Use `--oidc-admin-role` to restrict administration while other users can still produce.
  [Hosted plaintext listeners](docs/web-sign-in.md#anonymous-plaintext-listeners) require a separate opt-in.
- **Local connections.** Use `--profiles-file /path/to/connections.json --cluster NAME`
  to offer a separate set of profiles. Supply `--inspector-config` too if they
  should share local inspector settings. Hosted and network listeners keep
  saved schemas and field formats in the browser.
- **Colors.** Use **Toggle color** in the inspector or press comma (`,`) with
  TUI shortcuts enabled. JSON and Protobuf use the same colors for each data
  type in formatted text and trees.
- **Word wrap.** Use **Word wrap** in a tree or press Shift+W with TUI shortcuts enabled. Trees start wrapped in the browser and unwrapped in the terminal. The local clients share your choice once you change it.
- **Inspection.** Messages over 8 KiB open as previews by default. **Load full
  message** (`v`) uses the selected view and turns off **Follow newest** while
  consumption continues. In Compare, `v` loads the left side and Shift+V the right.
  Enable **Autoload large messages** (Shift+L) to load full values automatically
  for this topic. **Raw** and **JSON formatted** accept up to 8 MiB. Other decoders accept up to 1 MiB.
  Use **Download value** for larger records. Web reads values over 64 KiB from
  Kafka on demand while available. Local servers can also retain
  larger values on disk with `--payload-storage-mib` (off by default).
  Switching topics or reconnecting clears unsaved inspector schemas.
  Use the terminal for inline Protobuf editing.

### Screenshots

![Topics and the incoming message rate for one partition.](docs/screenshots/web-topics.jpg)

![Two checked records and a Protobuf shipment with its message-type header above the expanded tree.](docs/screenshots/web-messages.jpg)

![A pinned Protobuf shipment compared with another checked record.](docs/screenshots/web-comparison.jpg)

<img src="docs/screenshots/web-groups-phone.jpg" alt="Consumer-group lag at phone width." width="350">
