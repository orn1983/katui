package katui

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kerr"
)

var (
	brokerLabel      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	errBlockedBroker = errors.New("Kafka broker is outside the allowed host and port list")
	errNoClientCert  = errors.New("the broker did not request a client certificate")
)

// Operator allowlist entries always require an exact host and explicit port.
func validBrokerAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || len(host) > 253 || net.JoinHostPort(host, port) != address {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && !ip.Unmap().IsUnspecified()
	}
	for label := range strings.SplitSeq(host, ".") {
		if !brokerLabel.MatchString(label) {
			return false
		}
	}
	return true
}

type hostedDialer struct {
	allowed map[string]bool
	config  *tls.Config // nil only for a separately allowlisted, anonymous connection
	timeout time.Duration
}

func (t *hostedDialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	// The initial seeds are only a starting point. Kafka can return different
	// hostnames in metadata, coordinator responses and later refreshes.
	address = strings.ToLower(address)
	if network != "tcp" || !t.allowed[address] {
		return nil, errBlockedBroker
	}
	dialer := &net.Dialer{Timeout: t.timeout}
	if t.config == nil {
		return dialer.DialContext(ctx, network, address)
	}
	cfg := t.config.Clone()
	cfg.ServerName, _, _ = net.SplitHostPort(address)
	requested := false
	if len(cfg.Certificates) != 0 {
		cfg.GetClientCertificate = func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			requested = true
			cert := &cfg.Certificates[0]
			return cert, info.SupportsCertificate(cert)
		}
	}
	d := tls.Dialer{Config: cfg, NetDialer: dialer}
	conn, err := d.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	// A TLS listener without client authentication should never silently
	// turn the user's mTLS profile into an anonymous Kafka connection.
	if len(cfg.Certificates) != 0 && !requested {
		conn.Close()
		return nil, errNoClientCert
	}
	return conn, nil
}

func brokerAllowlist(allowed []string) (map[string]bool, error) {
	hosts := make(map[string]bool, len(allowed))
	for _, entry := range allowed {
		entry = strings.ToLower(entry)
		if !validBrokerAddress(entry) {
			return nil, errors.New("expected exact Kafka host:port entries, including advertised brokers")
		}
		hosts[entry] = true
	}
	return hosts, nil
}

func hostedConnector(allowed, plaintext []string) (webui.Connector, error) {
	if len(allowed)+len(plaintext) == 0 {
		return nil, errors.New("specify at least one allowed Kafka host:port")
	}
	secure, err := brokerAllowlist(allowed)
	if err != nil {
		return nil, err
	}
	// Only the first address in each group is a user-selectable seed.
	// Advertised listeners belong to that seed, never to all sessions.
	anonymous := make(map[string]map[string]bool, len(plaintext))
	for _, group := range plaintext {
		addresses := strings.Split(strings.ToLower(group), ",")
		listeners, err := brokerAllowlist(addresses)
		if err != nil {
			return nil, err
		}
		for addr := range listeners {
			if secure[addr] {
				return nil, errors.New("a Kafka host:port cannot be listed for both TLS and plaintext")
			}
		}
		if anonymous[addresses[0]] != nil {
			return nil, errors.New("duplicate plaintext bootstrap broker")
		}
		anonymous[addresses[0]] = listeners
	}
	return func(ctx context.Context, input webui.Connection) (*webui.KafkaSession, error) {
		// A session uses a single transport, even on metadata refreshes and
		// reconnects. A failed TLS handshake must never select plaintext.
		o, err := hostedOptions(secure, anonymous, input)
		if err != nil {
			return nil, err
		}
		b := &broker{options: o}
		if err := b.open(); err != nil {
			return nil, errors.New("invalid Kafka client settings")
		}
		// Force a real handshake before declaring success. No topic or
		// administrative permissions are required to discover the brokers.
		ctx, cancel := context.WithTimeout(ctx, o.timeout)
		defer cancel()
		md, err := b.admin.BrokerMetadata(ctx)
		if err != nil || len(md.Brokers) == 0 {
			b.close()
			if input.Plaintext {
				return nil, errors.New("could not connect to the anonymous Kafka listener. Check broker reachability and port")
			}
			return nil, hostedConnectError(err)
		}
		for _, node := range md.Brokers {
			if !o.hosted.allowed[net.JoinHostPort(strings.ToLower(node.Host), strconv.Itoa(int(node.Port)))] {
				b.close()
				return nil, errBlockedBroker
			}
		}
		principal := input.Username
		if input.Plaintext {
			principal = "anonymous"
		} else if principal == "" {
			// For mTLS the broker controls the principal mapping. Identify
			// the authenticated leaf certificate without logging its contents.
			fingerprint := sha256.Sum256(o.hosted.config.Certificates[0].Certificate[0])
			principal = "sha256:" + hex.EncodeToString(fingerprint[:])
		}
		return &webui.KafkaSession{
			Principal: principal,
			Backend:   &webBroker{broker: b}, Cluster: cmp.Or(md.Cluster, o.cluster), ClusterID: md.Cluster, Close: b.close,
		}, nil
	}, nil
}

// Broker-generated authentication errors may contain user input.
func hostedConnectError(err error) error {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return errors.New("Kafka TLS verification failed. Check the CA, certificate dates and broker hostname")
	}
	switch {
	case errors.Is(err, errNoClientCert):
		return errNoClientCert
	case errors.Is(err, kerr.SaslAuthenticationFailed), errors.Is(err, kerr.UnsupportedSaslMechanism):
		return errors.New("Kafka authentication failed. Check the SASL mechanism, username and password")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("Kafka connection timed out")
	default:
		return errors.New("could not connect to Kafka. Check broker reachability, TLS certificates and credentials")
	}
}

// Match the Kafka client's default for user-supplied bootstrap addresses
// before checking the exact allowlist. Never infer a port from the policy.
func hostedSeeds(text string) string {
	seeds := strings.Split(strings.ToLower(text), ",")
	for i, seed := range seeds {
		seed = strings.TrimSpace(seed)
		if seed == "" {
			continue
		}
		if !strings.Contains(seed, ":") || strings.HasSuffix(seed, "]") {
			seeds[i] = seed + ":9092"
		} else if ip, err := netip.ParseAddr(seed); err == nil && ip.Is6() {
			seeds[i] = net.JoinHostPort(seed, "9092")
		}
	}
	return strings.Join(seeds, ",")
}

func hostedOptions(secure map[string]bool, anonymous map[string]map[string]bool, input webui.Connection) (options, error) {
	if strings.Count(input.Brokers, ",") >= 32 {
		return options{}, errors.New("specify at most 32 bootstrap brokers")
	}
	o := options{timeout: 10 * time.Second, profileName: input.Name, noCache: true}
	if err := o.setBrokers(hostedSeeds(input.Brokers)); err != nil {
		return options{}, errors.New("enter Kafka brokers as comma-separated host:port entries")
	}
	if input.Plaintext {
		if len(o.brokers) != 1 {
			return options{}, errors.New("choose one approved plaintext bootstrap broker")
		}
		hosts := anonymous[o.brokers[0]]
		if hosts == nil {
			return options{}, errBlockedBroker
		}
		if input.Mechanism != "" || input.Username != "" || input.Password != "" ||
			input.CA != "" || input.Cert != "" || input.Key != "" {
			return options{}, errors.New("plaintext connections cannot include credentials or TLS material")
		}
		o.security = &securityConfig{}
		o.hosted = &hostedDialer{allowed: hosts, timeout: o.timeout}
		return o, nil
	}
	seen := make(map[string]bool, len(o.brokers))
	for _, seed := range o.brokers {
		if !secure[seed] {
			return options{}, errBlockedBroker
		}
		if seen[seed] {
			return options{}, errors.New("remove duplicate bootstrap brokers")
		}
		seen[seed] = true
	}
	if len(input.CA)+len(input.Cert)+len(input.Key) > connectionFileLimit {
		return options{}, errors.New("combined TLS material exceeds 1 MiB")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if input.CA != "" {
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM([]byte(input.CA)) {
			return options{}, errors.New("enter a valid PEM CA certificate")
		}
	}
	if input.Cert != "" || input.Key != "" {
		cert, err := tls.X509KeyPair([]byte(input.Cert), []byte(input.Key))
		if err != nil {
			return options{}, errors.New("provide a PEM client certificate and its matching private key")
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	if input.Mechanism == "" {
		if len(cfg.Certificates) == 0 || input.Username != "" || input.Password != "" {
			return options{}, errors.New("select SASL authentication or provide a client certificate and key")
		}
	} else if strings.TrimSpace(input.Username) == "" || input.Password == "" ||
		strings.ContainsRune(input.Username, 0) || strings.ContainsRune(input.Password, 0) {
		return options{}, errors.New("SASL requires a username and password without NUL characters")
	}
	c := &securityConfig{TLS: true}
	c.SASL.Mechanism, c.SASL.Username, c.SASL.Password = input.Mechanism, input.Username, input.Password
	o.security = c
	o.hosted = &hostedDialer{allowed: secure, config: cfg, timeout: o.timeout}
	return o, nil
}
