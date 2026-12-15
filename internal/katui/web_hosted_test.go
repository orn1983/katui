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
	if _, err := hostedConnector(nil); err == nil {
		t.Fatal("accepted empty broker allowlist")
	}
	for _, address := range []string{"", "kafka", "*.example.org:9093", ":9093", "server:0", "server:65536",
		"bad..name:9093", "kafka:9093,other:9093", "kafka:9093/path", "user@kafka:9093", "kafka:+9093",
		"[invalid]:9093", "[fe80::1%en0]:9093", "[::]:9093", "0.0.0.0:9093"} {
		if _, err := hostedConnector([]string{address}); err == nil {
			t.Errorf("accepted broker allowlist entry %q", address)
		}
	}
	connect, err := hostedConnector([]string{"Kafka.Example.org:9093", "[::1]:9093"})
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

func hostedTestConnector(t *testing.T, cluster *kfake.Cluster, caFile string) (webui.Connector, webui.Connection) {
	t.Helper()
	addresses := cluster.ListenAddrs()
	connect, err := hostedConnector(addresses)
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
	if result := rejected.Send(ctx); result.Acknowledged || !strings.Contains(result.Message, "TOPIC_AUTHORIZATION_FAILED") {
		t.Fatalf("expected a Kafka ACL rejection for the reader: %s", result.Message)
	}
	plan, err := owner.PrepareProduce(ctx, draft, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := plan.Send(ctx); !result.Acknowledged {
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
			}
		})
	}
}
