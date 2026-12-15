package katui

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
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

// Use a positive list of exact destinations. No wildcard, default port, URL,
// userinfo, IP zone or partial hostname matching.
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

type hostedTLS struct {
	allowed map[string]bool
	config  *tls.Config
	timeout time.Duration
}

func (t *hostedTLS) dial(ctx context.Context, network, address string) (net.Conn, error) {
	// The initial seeds are only a starting point. Kafka can return different
	// hostnames in metadata, coordinator responses and later refreshes.
	address = strings.ToLower(address)
	if network != "tcp" || !t.allowed[address] {
		return nil, errBlockedBroker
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
	d := tls.Dialer{Config: cfg, NetDialer: &net.Dialer{Timeout: t.timeout}}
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

func hostedConnector(allowed []string) (webui.Connector, error) {
	if len(allowed) == 0 {
		return nil, errors.New("specify at least one allowed Kafka host:port")
	}
	hosts := make(map[string]bool, len(allowed))
	for _, entry := range allowed {
		entry = strings.ToLower(entry)
		if !validBrokerAddress(entry) {
			return nil, errors.New("expected exact Kafka host:port entries, including advertised brokers")
		}
		hosts[entry] = true
	}
	return func(ctx context.Context, input webui.Connection) (*webui.KafkaSession, error) {
		o, err := hostedOptions(hosts, input)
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
			return nil, hostedConnectError(err)
		}
		for _, node := range md.Brokers {
			if !hosts[net.JoinHostPort(strings.ToLower(node.Host), strconv.Itoa(int(node.Port)))] {
				b.close()
				return nil, errBlockedBroker
			}
		}
		return &webui.KafkaSession{
			Backend: &webBroker{broker: b}, Cluster: cmp.Or(md.Cluster, o.cluster), Close: b.close,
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

func hostedOptions(hosts map[string]bool, input webui.Connection) (options, error) {
	if strings.Count(input.Brokers, ",") >= 32 {
		return options{}, errors.New("specify at most 32 bootstrap brokers")
	}
	o := options{timeout: 10 * time.Second, profileName: input.Name, noCache: true}
	if err := o.setBrokers(strings.ToLower(input.Brokers)); err != nil {
		return options{}, errors.New("enter Kafka brokers as comma-separated host:port entries")
	}
	seen := make(map[string]bool, len(o.brokers))
	for _, seed := range o.brokers {
		if !hosts[seed] {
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
	o.hostedTLS = &hostedTLS{allowed: hosts, config: cfg, timeout: o.timeout}
	return o, nil
}
