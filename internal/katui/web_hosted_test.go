package katui

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestHostedBrokerValidation(t *testing.T) {
	if _, err := hostedConnector(nil, nil); err == nil {
		t.Fatal("accepted empty broker allowlist")
	}
	if _, err := hostedConnector([]string{"kafka:9093,other:9093"}, nil); err == nil {
		t.Fatal("TLS entries require one exact host:port per flag")
	}
	for _, address := range []string{"", "kafka", "*.example.org:9093", ":9093", "server:0", "server:65536",
		"bad..name:9093", "kafka:9093/path", "user@kafka:9093", "kafka:+9093",
		"[invalid]:9093", "[fe80::1%en0]:9093", "[::]:9093", "0.0.0.0:9093"} {
		if _, err := hostedConnector([]string{address}, nil); err == nil {
			t.Errorf("accepted broker allowlist entry %q", address)
		}
		if _, err := hostedConnector(nil, []string{"seed:9092," + address}); err == nil {
			t.Errorf("accepted plaintext broker allowlist entry %q", address)
		}
	}
	connect, err := hostedConnector([]string{"Kafka.Example.org:9093", "[::1]:9093"}, []string{"kafka.example.org:9092"})
	if err != nil {
		t.Fatal(err)
	}
	const secret = "value-that-must-stay-private"
	// No network operations in validation cases, even if a regression
	// allows an invalid request past the input checks.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		alter func(*webui.Connection)
		want  string
	}{
		{func(c *webui.Connection) { c.Brokers += ",other:9093" }, "outside"},
		{func(c *webui.Connection) { c.Brokers += ", Kafka.Example.org:9093" }, "duplicate"},
		{func(c *webui.Connection) { c.Brokers += strings.Repeat(",[::1]:9093", 32) }, "at most 32"},
		{func(c *webui.Connection) { c.Brokers = "kafka.example.org:9092" }, "outside"},
		{func(c *webui.Connection) { c.Brokers = "kafka.example.org:9093/" + secret }, "host:port"},
		{func(c *webui.Connection) { c.Mechanism, c.Username, c.Password = "", "", "" }, "SASL"},
		{func(c *webui.Connection) { c.Username = "user\x00admin" }, "SASL"},
		{func(c *webui.Connection) { c.Password = "" }, "SASL"},
		{func(c *webui.Connection) { c.Mechanism = secret }, "settings"},
		{func(c *webui.Connection) { c.Key = secret }, "PEM"},
		{func(c *webui.Connection) { c.CA = "/not/a/path/" + secret }, "PEM"},
		{func(c *webui.Connection) { c.CA = strings.Repeat("x", connectionFileLimit+1) }, "1 MiB"},
	} {
		in := webui.Connection{Brokers: "kafka.example.org:9093, [::1]:9093", Mechanism: "PLAIN", Username: "test", Password: secret}
		tc.alter(&in)
		b, err := connect(ctx, in)
		if err == nil || b != nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("expected sanitized %q rejection, got %v", tc.want, err)
		}
	}
}

func TestHostedDefaultBrokerPort(t *testing.T) {
	secure := map[string]bool{"kafka.example.org:9092": true, "other:9093": true, "[::1]:9092": true}
	anonymous := map[string]map[string]bool{"internal:9092": {"internal:9092": true, "node:9092": true}}
	input := webui.Connection{
		Brokers: " Kafka.Example.org, other:9093, [::1] ", Mechanism: "SCRAM-SHA-512",
		Username: "reader", Password: "test-password",
	}
	o, err := hostedOptions(secure, anonymous, input)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(o.brokers, ","); got != "kafka.example.org:9092,other:9093,[::1]:9092" || !o.security.TLS {
		t.Fatalf("unexpected TLS bootstrap addresses %q", got)
	}
	input.Brokers = "::1"
	if o, err := hostedOptions(secure, anonymous, input); err != nil || o.cluster != "[::1]:9092" {
		t.Fatalf("bare IPv6 seed: %q, %v", o.cluster, err)
	}
	input.Brokers = "kafka.example.org,kafka.example.org:9092"
	if _, err := hostedOptions(secure, anonymous, input); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("duplicate after port normalization: %v", err)
	}
	for _, seed := range []string{"other", "unknown", "internal", "kafka.example.org:", "kafka.example.org:9093"} {
		input.Brokers = seed
		if _, err := hostedOptions(secure, anonymous, input); !errors.Is(err, errBlockedBroker) {
			t.Errorf("expected blocked TLS seed %q, got %v", seed, err)
		}
	}
	input = webui.Connection{Brokers: "internal", Plaintext: true}
	if o, err := hostedOptions(secure, anonymous, input); err != nil || o.brokers[0] != "internal:9092" || o.security.TLS {
		t.Fatalf("invalid plaintext bootstrap: %v", err)
	}
	for _, seed := range []string{"node", "kafka.example.org"} {
		input.Brokers = seed
		if _, err := hostedOptions(secure, anonymous, input); !errors.Is(err, errBlockedBroker) {
			t.Errorf("expected blocked plaintext seed %q, got %v", seed, err)
		}
	}
}

func hostedTestConnector(t *testing.T, cluster *kfake.Cluster, caFile string) (webui.Connector, webui.Connection) {
	t.Helper()
	addresses := cluster.ListenAddrs()
	connect, err := hostedConnector(addresses, nil)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	return connect, webui.Connection{Name: "Test", Brokers: addresses[0], CA: string(ca)}
}

func TestHostedKafkaConnections(t *testing.T) {
	ca, cert := writePropertiesTestCA(t, t.TempDir())
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.TLS(&tls.Config{Certificates: []tls.Certificate{cert}}),
		kfake.EnableSASL(), kfake.EnableACLs(), kfake.SeedTopics(1, "public", "private"),
		kfake.Superuser("SCRAM-SHA-512", "owner", "owner-pass"),
		kfake.User("SCRAM-SHA-256", "reader", "reader-pass", kfake.ACL{
			Resource: kmsg.ACLResourceTypeTopic, Name: "public", Operation: kmsg.ACLOperationRead, Allow: true,
		}), kfake.Superuser("PLAIN", "another", "plaintext-pass"))
	t.Cleanup(cluster.Close)
	connect, input := hostedTestConnector(t, cluster, ca)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	input.Mechanism, input.Username, input.Password = "SCRAM-SHA-512", "owner", "owner-pass"
	for _, tc := range []struct {
		alter func(*webui.Connection)
		want  string
	}{
		{func(c *webui.Connection) { c.Password = "wrong-password" }, "SASL"},
		{func(c *webui.Connection) { c.CA = "" }, "TLS verification"},
		{func(c *webui.Connection) { c.CA = ca }, "PEM"},
	} {
		invalid := input
		tc.alter(&invalid)
		if conn, err := connect(ctx, invalid); err == nil || conn != nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), invalid.Password) {
			t.Fatalf("expected sanitized rejection, got %v", err)
		}
	}
	request, finish := context.WithCancel(ctx)
	owner, err := connect(request, input)
	finish()
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	b := owner.Backend.(*webBroker)
	if !b.noCache || b.store != nil || b.config != "" || !b.scramUsesTLS() || b.skipsTLSVerification() {
		t.Fatal("hosted connection enabled disk persistence or lost TLS verification")
	}
	if _, err := b.kafkaOptions(ca); err == nil || !strings.Contains(err.Error(), "in-memory") {
		t.Fatal("hosted client accepted a server-side security profile")
	}
	input.Mechanism, input.Username, input.Password = "SCRAM-SHA-256", "reader", "reader-pass"
	reader, err := connect(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if owner.Principal != "owner" || reader.Principal != "reader" {
		t.Fatal("wrong Kafka audit identity")
	}
	if owner.Cluster == "" || owner.Cluster != reader.Cluster {
		t.Fatal("inconsistent Kafka cluster identity")
	}
	adminView := owner.Monitor(ctx, webui.MonitorRequest{RefreshMetadata: true, Idle: true})
	readView := reader.Monitor(ctx, webui.MonitorRequest{RefreshMetadata: true, Idle: true})
	if len(adminView.Topics) != 2 || len(readView.Topics) != 1 || readView.Topics[0].Name != "public" {
		t.Fatalf("expected distinct ACL-restricted snapshots, got %v (%v), %v (%v)", adminView.Topics, adminView.TopicsError, readView.Topics, readView.TopicsError)
	}
	if _, err := reader.Inventory(ctx, "acls"); err == nil {
		t.Fatal("restricted reader inherited the other user's ACL privileges")
	}
	if _, err := owner.PrepareAdmin(ctx, webui.AdminDraft{Action: "scram-add", Target: "demo", Mechanism: "SCRAM-SHA-256"}); err != nil {
		t.Fatal(err)
	}
	draft := webui.Draft{Topic: "public", Value: "synthetic"}
	rejected, err := reader.PrepareProduce(ctx, draft, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := rejected.Send(ctx); result.Acknowledged || result.Uncertain || !strings.Contains(result.Message, "TOPIC_AUTHORIZATION_FAILED") {
		t.Fatalf("expected a Kafka ACL rejection for the reader: %s", result.Message)
	}
	plan, err := owner.PrepareProduce(ctx, draft, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := plan.Send(ctx); !result.Acknowledged || result.Uncertain || result.Delivered == nil || result.Delivered.Topic != draft.Topic || result.Delivered.ID != 0 || result.Offset != 0 {
		t.Fatal(result.Message)
	}
	var value string
	err = reader.Read(ctx, webui.ReadOptions{Topic: "public", Partitions: []int32{0}, Start: "beginning"}, nil, func(update webui.Update) bool {
		if len(update.Records) > 0 {
			value = update.Records[0].Value.Text
		}
		return true
	})
	if err != nil || value != "synthetic" {
		t.Fatalf("reader did not get the expected record: %q, %v", value, err)
	}
	input.Mechanism, input.Username, input.Password = "PLAIN", "another", "plaintext-pass"
	plain, err := connect(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	plain.Close()

	checkHostedBrokerChange(t, ctx, cluster, connect, input, b)
}

func TestHostedPlaintextListeners(t *testing.T) {
	for _, entries := range [][]string{
		{"seed:9092,node:9092", "SEED:9092"},
		{"seed:9092,Secure:9093"},
		{"seed:9092,"},
		{"*.example.org:9092,node:9092"},
	} {
		if _, err := hostedConnector([]string{"secure:9093"}, entries); err == nil {
			t.Errorf("invalid listener group accepted: %v", entries)
		}
	}
	cluster := kfake.MustCluster(kfake.NumBrokers(2))
	t.Cleanup(cluster.Close)
	addrs := cluster.ListenAddrs()
	connect, err := hostedConnector(nil, []string{strings.Join(addrs, ","), "unrelated:9092,other:9092"})
	if err != nil {
		t.Fatal(err)
	}
	input := webui.Connection{Plaintext: true, Brokers: addrs[0]}
	s, err := connect(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Principal != "anonymous" {
		t.Fatalf("plaintext identity = %q", s.Principal)
	}
	if _, err := s.Backend.(*webBroker).hosted.dial(t.Context(), "tcp", "other:9092"); !errors.Is(err, errBlockedBroker) {
		t.Errorf("unrelated advertised broker was reachable: %v", err)
	}
	for _, seed := range []string{addrs[1], "other:9092"} {
		input.Brokers = seed
		if _, err := connect(t.Context(), input); !errors.Is(err, errBlockedBroker) {
			t.Errorf("advertised-only seed %q: %v", seed, err)
		}
	}
	input.Brokers = addrs[0] + ",unrelated:9092"
	if _, err := connect(t.Context(), input); err == nil || !strings.Contains(err.Error(), "one approved") {
		t.Fatalf("mixed plaintext groups: %v", err)
	}
}

func TestHostedPlaintext(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "example"))
	t.Cleanup(cluster.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	seed := cluster.ListenAddrs()[0]
	connect, err := hostedConnector(nil, []string{seed})
	if err != nil {
		t.Fatal(err)
	}
	const secret = "must-not-be-echoed"
	for _, invalid := range []webui.Connection{
		{Mechanism: "PLAIN"}, {Username: secret}, {Password: secret},
		{CA: secret}, {Cert: secret}, {Key: secret},
		{Mechanism: "SCRAM-SHA-512", Username: "test", Password: secret},
	} {
		invalid.Brokers, invalid.Plaintext = seed, true
		if client, err := connect(ctx, invalid); err == nil || client != nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("expected sanitized credential rejection, got %v", err)
		}
	}
	input := webui.Connection{Brokers: seed, Plaintext: true}
	session, err := connect(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	b := session.Backend.(*webBroker)
	if b.scramUsesTLS() || !b.noCache || b.store != nil {
		t.Fatal("plaintext session reported TLS or enabled disk persistence")
	}
	view := session.Monitor(ctx, webui.MonitorRequest{RefreshMetadata: true, Idle: true})
	if len(view.Topics) != 1 || view.Topics[0].Name != "example" {
		t.Fatalf("unexpected plaintext snapshot: %v (%v)", view.Topics, view.TopicsError)
	}
	checkHostedBrokerChange(t, ctx, cluster, connect, input, b)

	// Listing the new broker for TLS must not authorize it for plaintext,
	// even via another broker's metadata.
	addresses := cluster.ListenAddrs()
	mixed, err := hostedConnector(addresses[1:], []string{seed})
	if err != nil {
		t.Fatal(err)
	}
	for _, seeds := range []string{seed, addresses[1]} {
		input.Brokers = seeds
		if client, err := mixed(ctx, input); client != nil || !errors.Is(err, errBlockedBroker) {
			t.Fatalf("expected TLS-only broker rejection with seeds %q, got %v", seeds, err)
		}
	}
}

func TestHostedPlaintextReviewedWrites(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cluster.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	seed := cluster.ListenAddrs()[0]
	connect, err := hostedConnector(nil, []string{seed})
	if err != nil {
		t.Fatal(err)
	}
	session, err := connect(ctx, webui.Connection{Brokers: seed, Plaintext: true})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	for _, action := range []string{"scram-add", "scram-rotate"} {
		draft := webui.AdminDraft{Action: action, Target: "fixture", Mechanism: "SCRAM-SHA-512", Iterations: scramDefaultIterations}
		if _, err := session.PrepareAdmin(ctx, draft); !errors.Is(err, errSCRAMRequiresTLS) {
			t.Errorf("%s over plaintext: expected TLS requirement, got %v", action, err)
		}
	}

	const topic = "hosted-plaintext-fixture"
	apply := func(draft webui.AdminDraft) {
		t.Helper()
		review, err := session.PrepareAdmin(ctx, draft)
		if err != nil {
			t.Fatalf("review %s: %v", draft.Action, err)
		}
		if review.Confirm != topic || review.Password {
			t.Fatalf("unexpected confirmation for %s", draft.Action)
		}
		if result := review.Apply(ctx, ""); !result.Accepted {
			t.Fatalf("apply %s: %s", draft.Action, result.Message)
		}
	}
	apply(webui.AdminDraft{Action: "topic-create", Target: topic, Partitions: 1, Replicas: 1})
	draft := webui.Draft{Topic: topic, Value: "synthetic"}
	review, err := session.PrepareProduce(ctx, draft, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := review.Send(ctx); !result.Acknowledged {
		t.Fatal(result.Message)
	}

	var records []webui.Record
	read := webui.ReadOptions{Topic: topic, Partitions: []int32{0}, Start: "beginning"}
	err = session.Read(ctx, read, nil, func(update webui.Update) bool {
		records = append(records, update.Records...)
		return true
	})
	if err != nil || len(records) != 1 || records[0].Value.Text != draft.Value {
		t.Fatalf("expected one synthetic record, got %v, %v", records, err)
	}
	apply(webui.AdminDraft{Action: "topic-delete", Target: topic})
	if cluster.TopicInfo(topic) != nil {
		t.Fatal("topic still exists after deletion")
	}
}

func checkHostedBrokerChange(t *testing.T, ctx context.Context, cluster *kfake.Cluster, connect webui.Connector, input webui.Connection, b *webBroker) {
	t.Helper()
	// The operator approved only the original seed. Changes after login
	// must be enforced even when routing a request directly to a node ID.
	node, _, err := cluster.AddNode(-1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connect(ctx, input); !errors.Is(err, errBlockedBroker) {
		t.Fatalf("unexpected broker metadata rejection: %v", err)
	}
	if err := b.client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.client.Broker(int(node)).Request(ctx, kmsg.NewPtrListGroupsRequest()); !errors.Is(err, errBlockedBroker) {
		t.Fatalf("new broker did not go through the hosted dialer: %v", err)
	}
}

func TestHostedMutualTLS(t *testing.T) {
	ca, cert := writePropertiesTestCA(t, t.TempDir())
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, clientAuth := range []tls.ClientAuthType{tls.RequireAndVerifyClientCert, tls.NoClientCert} {
		t.Run(clientAuth.String(), func(t *testing.T) {
			trusted := x509.NewCertPool()
			client, err := x509.ParseCertificate(cert.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			trusted.AddCert(client)
			cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.TLS(&tls.Config{
				Certificates: []tls.Certificate{cert}, ClientAuth: clientAuth, ClientCAs: trusted,
			}))
			t.Cleanup(cluster.Close)
			connect, input := hostedTestConnector(t, cluster, ca)
			input.Cert, input.Key = input.CA, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
			conn, err := connect(t.Context(), input)
			if clientAuth == tls.NoClientCert {
				if !errors.Is(err, errNoClientCert) || conn != nil {
					t.Fatalf("expected rejection of anonymous fallback, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			} else {
				conn.Close()
				if !strings.HasPrefix(conn.Principal, "sha256:") || len(conn.Principal) != len("sha256:")+64 {
					t.Fatal("missing client certificate fingerprint")
				}
			}
		})
	}
}
