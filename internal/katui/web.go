package katui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

func (b *webBroker) Read(ctx context.Context, read webui.ReadOptions, pause <-chan bool, emit func(webui.Update) bool) error {
	topic := read.Topic
	// Validate the selection against the configured broker's metadata.
	req, done := context.WithTimeout(ctx, b.timeout)
	md, err := b.metadata(req, topic)
	done()
	if err != nil {
		return err
	}
	t, ok := md[topic]
	if !ok || t.Err != nil {
		return errors.New("topic unavailable")
	}
	for _, partition := range read.Partitions {
		if _, ok := t.Partitions[partition]; !ok {
			return fmt.Errorf("partition %d unavailable", partition)
		}
	}
	start := startEnd
	switch read.Start {
	case "recent":
		start = startRecent
	case "beginning":
		start = startBeginning
	case "timestamp":
		if _, err := timestamp(read.Timestamp); err != nil {
			return err
		}
		start = startTimestamp
	case "offset":
		start = startOffset
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	store := b.store
	if store == nil {
		store = newPayloadStore("", 0)
		defer store.close()
	}
	opts := consumeOptions{partitions: read.Partitions, start: start, recent: read.Recent,
		offset: read.Offset, timestamp: read.Timestamp, limit: read.Limit, follow: read.Follow,
		key: read.Key, value: read.Value, keyOp: read.KeyOp, valueOp: read.ValueOp}
	session := &readerSession{wake: make(chan struct{}, 1)}
	if pause != nil {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case paused := <-pause:
					session.setPaused(paused)
				}
			}
		}()
	}
	b.readRecords(ctx, session, topic, opts, store, func(u readerUpdate) {
		records := make([]webui.Record, 0, len(u.records))
		for _, r := range u.records {
			record := webui.Record{
				Partition: r.id.Partition, Offset: strconv.FormatInt(r.id.offset, 10),
				Key: webPreview(r.key, 256, false), KeyMissing: r.key == nil,
				Value: webPreview(r.value, 8192, true), ValueMissing: r.value == nil,
				ValueBytes: r.valueSize, HeaderCount: r.headerCount,
			}
			if r.valueSize > len(r.value) {
				record.Value.Truncated = true
			}
			if r.value != nil {
				record.CanDownload = true
				record.Payload = b.webPayload(u.topicID, r)
			}
			if record.Value.Encoding == "json" {
				raw := webPreview(r.value, 8192, false)
				record.Raw = &raw
			}
			for _, header := range r.headers[:min(len(r.headers), 16)] {
				record.Headers = append(record.Headers, webui.Header{
					Key: header.Key, Value: webPreview(header.Value, 256, false), Missing: header.Value == nil,
				})
			}
			if !r.timestamp.IsZero() {
				record.Timestamp = r.timestamp.UTC().Format(time.RFC3339Nano)
			}
			records = append(records, record)
		}
		if !emit(webui.Update{State: u.state, Info: u.info, Scanned: u.scanned, Matched: u.matched, Records: records}) {
			for _, r := range u.records {
				r.discardPayload()
			}
			cancel()
		}
	})
	return nil
}

func (b *webBroker) webPayload(topicID kadm.TopicID, r *storedRecord) *webui.Payload {
	if r.fullAvailable() {
		return &webui.Payload{
			Open:    func(context.Context) (io.ReadCloser, error) { return r.openFull() },
			Release: r.discardPayload, ProtoHints: r.protoTypeHints,
		}
	}
	// Keep only the identity and digest when disk retention is disabled or full.
	// The original reader may already be closed when this row is inspected.
	id, size, digest := r.id, r.valueSize, r.valueHash
	return &webui.Payload{ProtoHints: r.protoTypeHints, Open: func(ctx context.Context) (io.ReadCloser, error) {
		ctx, cancel := context.WithTimeout(ctx, b.timeout)
		defer cancel()
		topics, err := b.metadata(ctx, id.Topic)
		if err != nil {
			return nil, err
		}
		md, ok := topics[id.Topic]
		if !ok || errors.Is(md.Err, kerr.UnknownTopicOrPartition) || md.Err == nil && md.ID != topicID {
			return nil, webui.ErrPayloadExpired
		}
		if md.Err != nil {
			return nil, md.Err
		}
		part, ok := md.Partitions[id.Partition]
		if !ok || part.Err != nil || part.Leader < 0 {
			return nil, kerr.LeaderNotAvailable
		}
		batch := readerFetch{leader: part.Leader, partitions: []int32{id.Partition}}
		// Kafka returns at least the first complete batch even if it exceeds
		// the byte budget. Avoid fetching unrelated batches after that.
		parts, err := b.fetchPartitions(ctx, md, batch, map[int32]readPosition{id.Partition: {next: id.offset}}, 1)
		if err != nil {
			return nil, err
		}
		if len(parts) != 1 || parts[0].Partition != id.Partition {
			return nil, io.ErrUnexpectedEOF
		}
		result, _ := kgo.ProcessFetchPartition(kgo.ProcessFetchPartitionOpts{
			Topic: id.Topic, Partition: id.Partition, Offset: id.offset,
		}, &parts[0], b.client.OptValue(kgo.WithDecompressor).(kgo.Decompressor), nil)
		if errors.Is(result.Err, kerr.OffsetOutOfRange) || errors.Is(result.Err, kerr.UnknownTopicID) {
			return nil, webui.ErrPayloadExpired
		}
		if result.Err != nil {
			return nil, result.Err
		}
		// Compaction can return the next higher offset. Even an exact offset
		// can refer to different bytes after log truncation or topic recreation.
		for _, row := range result.Records {
			if row.Offset == id.offset && len(row.Value) == size && sha256.Sum256(row.Value) == digest {
				return io.NopCloser(bytes.NewReader(row.Value)), nil
			}
		}
		return nil, webui.ErrPayloadExpired
	}}
}

func webPreview(data []byte, limit int, pretty bool) webui.Preview {
	view := webui.Preview{Encoding: "text", Truncated: len(data) > limit}
	preview := data[:min(len(data), limit)]
	if utf8.Valid(data) {
		for !utf8.Valid(preview) {
			preview = preview[:len(preview)-1]
		}
		if pretty && !view.Truncated {
			var buf bytes.Buffer
			if json.Indent(&buf, preview, "", "  ") == nil && buf.Len() <= limit*2 {
				preview, view.Encoding = buf.Bytes(), "json"
			}
		}
		view.Text = string(preview)
	} else {
		view.Text, view.Encoding = base64.StdEncoding.EncodeToString(preview), "base64"
	}
	return view
}

// RunWeb keeps local profiles and hosted, per-login connections mutually exclusive.
func RunWeb(ctx context.Context, args []string) int {
	flags := flag.NewFlagSet("katui-web", flag.ContinueOnError)
	showVersion := flags.Bool("version", false, "print version")
	address := flags.String("listen", "127.0.0.1:8080", "HTTP listen address")
	hosts := make(webui.AllowedHosts)
	flags.Func("allowed-host", "additional trusted HTTP hostname without a port (repeatable)", hosts.Add)
	var seeds string
	for _, name := range []string{"b", "bootstrap-server"} {
		flags.StringVar(&seeds, name, "", "comma-separated Kafka brokers")
	}
	profile := flags.String("cluster", "", "use one saved profile (default on loopback: choose from Katui's saved profiles)")
	clusterFile := flags.String("profiles-file", "", "server-side connection profile catalog to make available in the browser")
	inspector := flags.String("inspector-config", "", "local inspector preferences (defaults to Katui's inspectors.json on loopback)")
	config := flags.String("client-config", "", "server-side JSON broker connection settings")
	sizeConfig := flags.String("size-client-config", "", "optional server-side JSON disk-query connection settings")
	allowProduce := flags.Bool("enable-produce", false, "allow reviewed message production using the configured Kafka identity")
	allowAdmin := flags.Bool("enable-admin", false, "allow reviewed topic, group, ACL, and SCRAM changes using the configured Kafka identity")
	payloadMiB := flags.Int64("payload-storage-mib", 0, "shared temporary storage for retained payloads larger than 64 KiB")
	var login webui.OIDCConfig
	kafkaOnly := flags.Bool("kafka-only", false, "hosted mode: use the Kafka connection picker without an external sign-in")
	flags.StringVar(&login.Origin, "public-url", "", "hosted mode: external HTTPS origin, e.g. https://katui.example.com")
	flags.StringVar(&login.Issuer, "oidc-issuer", "", "hosted mode: OpenID Connect issuer URL")
	flags.StringVar(&login.ClientID, "oidc-client-id", "", "hosted mode: OIDC client ID (set KATUI_OIDC_CLIENT_SECRET)")
	flags.StringVar(&login.RequiredRole, "oidc-role", "", "hosted mode: require this exact role in the ID token's roles claim")
	flags.StringVar(&login.AdminRole, "oidc-admin-role", "", "hosted mode: restrict --enable-admin to this exact ID token role (default: all signed-in users). Does not restrict --enable-produce")
	var allowed, plaintext []string
	flags.Func("allow-broker", "hosted mode: verified TLS Kafka host:port including advertised brokers (repeatable)", func(value string) error {
		allowed = append(allowed, value)
		return nil
	})
	flags.Func("allow-plaintext-broker", "hosted mode: allow anonymous bootstrap:port[,advertised:port,...] without encryption (repeatable, read-only unless KATUI_ENABLE_PLAINTEXT_WRITES=true)", func(value string) error {
		plaintext = append(plaintext, value)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion && flags.NArg() == 0 {
		fmt.Println(flags.Name(), version)
		return 0
	}
	var secretSet bool
	login.ClientSecret, secretSet = os.LookupEnv("KATUI_OIDC_CLIENT_SECRET")
	deviceKey, keySet := os.LookupEnv("KATUI_DEVICE_KEY")
	plaintextWrites := os.Getenv("KATUI_ENABLE_PLAINTEXT_WRITES")
	if plaintextWrites != "" && plaintextWrites != "false" && plaintextWrites != "true" {
		fmt.Fprintln(os.Stderr, "katui-web: KATUI_ENABLE_PLAINTEXT_WRITES must be true or false")
		return 2
	}
	hosted := secretSet || keySet || *kafkaOnly || plaintextWrites == "true"
	emptyTarget, localFlag := false, false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "b", "bootstrap-server", "profiles-file", "cluster", "inspector-config":
			emptyTarget = emptyTarget || strings.TrimSpace(f.Value.String()) == ""
			localFlag = true
		case "allowed-host", "client-config", "size-client-config", "payload-storage-mib":
			localFlag = true
		case "allow-broker", "allow-plaintext-broker":
			hosted = true // Validated as a list by hostedConnector.
		case "public-url", "oidc-issuer", "oidc-client-id", "oidc-role", "oidc-admin-role":
			hosted = true
			emptyTarget = emptyTarget || strings.TrimSpace(f.Value.String()) == ""
		}
	})
	if flags.NArg() != 0 || emptyTarget || (seeds != "" && *profile != "") {
		fmt.Fprintln(os.Stderr, "katui-web: unexpected arguments, conflicting broker selections, or empty options. See --help.")
		return 2
	}
	features := webui.Features{Produce: *allowProduce, Admin: *allowAdmin}
	if hosted {
		if *kafkaOnly && (secretSet || keySet || login.Issuer != "" || login.ClientID != "" || login.RequiredRole != "" || login.AdminRole != "") {
			fmt.Fprintln(os.Stderr, "katui-web: --kafka-only cannot be combined with OIDC settings or KATUI_DEVICE_KEY")
			return 2
		}
		if keySet && deviceKey == "" {
			fmt.Fprintln(os.Stderr, "katui-web: KATUI_DEVICE_KEY cannot be empty")
			return 2
		}
		if localFlag || login.Origin == "" || (!*kafkaOnly && (login.Issuer == "" || login.ClientID == "" || login.ClientSecret == "")) {
			fmt.Fprintln(os.Stderr, "katui-web: hosted mode requires --public-url, an explicit broker allowlist and either --kafka-only or --oidc-issuer, --oidc-client-id and KATUI_OIDC_CLIENT_SECRET. Server profiles, --allowed-host and disk storage are disabled.")
			return 2
		}
		features.AllowPlaintext = len(plaintext) > 0
		features.AllowPlaintextWrites = plaintextWrites == "true"
		if features.AllowPlaintextWrites && (*kafkaOnly || !features.AllowPlaintext || (!features.Admin && !features.Produce)) {
			fmt.Fprintln(os.Stderr, "katui-web: KATUI_ENABLE_PLAINTEXT_WRITES requires OIDC, --allow-plaintext-broker and --enable-admin or --enable-produce")
			return 2
		}
		connect, err := hostedConnector(allowed, plaintext)
		if err != nil {
			fmt.Fprintln(os.Stderr, "katui-web:", err)
			return 2
		}
		if *kafkaOnly {
			err = webui.ServeKafkaOnly(ctx, *address, login.Origin, features, connect)
		} else {
			err = webui.ServeHosted(ctx, *address, login, deviceKey, features, connect)
		}
		if err != nil {
			log.Print("katui-web: ", err)
			return 1
		}
		return 0
	}
	automatic := seeds == "" && *profile == "" && *clusterFile == ""
	local := webui.LocalAddress(*address) && len(hosts) == 0
	if !local && (automatic || *inspector != "") {
		fmt.Fprintln(os.Stderr, "katui-web: automatic profile selection and --inspector-config require a loopback listener without --allowed-host.")
		return 2
	}
	// An explicit profile catalog can belong to a different user. Don't
	// implicitly mix their settings with the personal inspector file.
	features.SharedInspectors = local && (*clusterFile == "" || *inspector != "")
	if features.SharedInspectors && *inspector == "" {
		*inspector = inspectorPath()
	}
	if *payloadMiB < 0 || *payloadMiB > 1<<20 {
		fmt.Fprintln(os.Stderr, "katui-web: invalid payload storage quota")
		return 2
	}
	o := options{config: *config, sizeConfig: *sizeConfig, timeout: 10 * time.Second, profileName: *profile, inspector: expandHome(*inspector)}
	targets, err := webTargets(o, seeds, *clusterFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "katui-web:", err)
		return 2
	}
	var dir string
	if *payloadMiB > 0 {
		var err error
		dir, err = os.MkdirTemp("", "katui-web-payloads-*")
		if err != nil {
			log.Print("katui-web: ", err)
			return 1
		}
	}
	store := newPayloadStore(dir, *payloadMiB<<20)
	defer store.close()
	connections := make([]webui.Cluster, 0, len(targets))
	for _, target := range targets {
		b := &broker{options: target}
		defer b.close()
		name := b.profileName
		if name == "" {
			name = b.cluster
		}
		connection := webui.Cluster{Name: name, Backend: &webBroker{broker: b, store: store}}
		if automatic {
			connection.Connect = b.open
		} else if err := b.open(); err != nil {
			log.Printf("katui-web: profile %q: %v", name, err)
			return 1
		}
		connections = append(connections, connection)
	}
	features.OnDemand = automatic
	if local && *clusterFile == "" && seeds == "" {
		features.ProfileHistory = lastCluster()
	}
	if err := webui.Serve(ctx, *address, hosts, features, connections); err != nil {
		log.Print("katui-web: ", err)
		return 1
	}
	return 0
}

func (b *webBroker) PrepareProduce(ctx context.Context, input webui.Draft, schema webui.Schema) (webui.ProduceReview, error) {
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	draft := produceDraft{topic: input.Topic, key: input.Key, value: input.Value, partition: automaticPartition}
	if input.ProtoType != "" {
		active, ok := schema.(webSchema)
		if !ok {
			return webui.ProduceReview{}, errors.New("load a Protobuf schema first")
		}
		value, err := active.message(input.ProtoType, input.Value)
		if err != nil {
			return webui.ProduceReview{}, err
		}
		draft.protobuf = value
	}
	if input.Partition != nil {
		if *input.Partition < 0 {
			return webui.ProduceReview{}, errors.New("partition must be nonnegative")
		}
		draft.partition = *input.Partition
	}
	for _, header := range input.Headers {
		draft.headers = append(draft.headers, produceHeader{key: header.Key, value: header.Value})
	}
	plan, err := b.prepareProduce(ctx, draft)
	if err != nil {
		return webui.ProduceReview{}, err
	}
	return webui.ProduceReview{Summary: plan.preview(b.cluster), Send: func(ctx context.Context) webui.ProduceResult {
		ctx, cancel := context.WithTimeout(ctx, b.timeout)
		defer cancel()
		record, attempted, err := b.sendProduce(ctx, plan)
		result := webui.ProduceResult{
			Acknowledged: err == nil,
			Uncertain:    err != nil && attempted && !produceRejected(err),
			Message:      produceOutcome(record, attempted, err),
		}
		if err == nil {
			result.Delivered = &webui.PartitionRef{Topic: record.Topic, ID: record.Partition}
			result.Offset = record.Offset
		}
		return result
	}}, nil
}

// An explicit target never exposes other personal profiles. A supplied
// catalog is separate from the user's default connection file.
func webTargets(o options, seeds, file string) ([]options, error) {
	var profiles map[string]connectionProfile
	var err error
	automatic := file == "" && seeds == "" && o.profileName == ""
	if automatic {
		profiles, err = loadConnectionProfiles()
	} else if file != "" {
		profiles, err = readConnectionProfiles(file)
	}
	if err != nil {
		return nil, err
	}
	if automatic && len(profiles) == 0 {
		return nil, errors.New("no saved clusters. Save a profile in katui or supply -b host:port")
	}
	if file != "" && (len(profiles) == 0 || len(profiles) > 16) {
		return nil, errors.New("configure between 1 and 16 named Kafka profiles")
	}
	names := sortedKeys(profiles)
	if seeds == "" && o.profileName == "" {
		switch {
		case len(names) == 1:
			o.profileName = names[0]
		case !automatic || o.config != "" || o.sizeConfig != "":
			return nil, errors.New("choose a cluster with --cluster name before applying connection settings")
		}
	}
	var targets []options
	if seeds != "" || o.profileName != "" {
		if err := configureWebBroker(&o, seeds, profiles); err != nil {
			return nil, err
		}
		targets = append(targets, o)
	}
	for _, name := range names {
		if strings.TrimSpace(name) == "" || len(name) > 128 {
			return nil, errors.New("profile names must contain between 1 and 128 bytes")
		}
		if name == o.profileName {
			continue
		}
		other := options{timeout: o.timeout, profileName: name, inspector: o.inspector}
		if err := other.selectConnection(profiles[name]); err != nil {
			if automatic {
				log.Printf("katui-web: skipping profile %q: %v", name, err)
				continue
			}
			return nil, fmt.Errorf("profile %q: %w", name, err)
		}
		targets = append(targets, other)
	}
	if len(targets) == 0 {
		return nil, errors.New("no usable saved profiles. Select --cluster name and supply --client-config")
	}
	return targets, nil
}

func configureWebBroker(o *options, seeds string, profiles map[string]connectionProfile) error {
	if o.profileName == "" {
		o.setCachePolicy()
		return o.setBrokers(seeds)
	}
	if profiles == nil {
		var err error
		profiles, err = loadConnectionProfiles()
		if err != nil {
			return err
		}
	}
	profile, exists := profiles[o.profileName]
	if !exists {
		return fmt.Errorf("saved cluster %q was not found", o.profileName)
	}
	return o.selectConnection(profile)
}
