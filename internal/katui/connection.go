package katui

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

const connectionFileLimit = 1 << 20

type connectionProfile struct {
	Brokers        []string        `json:"brokers"`
	ClientConfig   string          `json:"client_config,omitempty"`
	Security       *securityConfig `json:"security,omitempty"`
	PromptPassword bool            `json:"prompt_password,omitempty"`
}

var errProfilePassword = errors.New("this cluster needs a password; open the interactive setup or supply --client-config")

func connectionProfilesPath() string {
	return defaultPath("XDG_CONFIG_HOME", ".config", "connections.json")
}

// Keep the last successful selection separate from the credentials. A missing
// or unwritable preference should never prevent opening a cluster.
type lastClusterFile string

func lastCluster() lastClusterFile {
	return lastClusterFile(defaultPath("XDG_CONFIG_HOME", ".config", "last-cluster.json"))
}

func (f lastClusterFile) Last() string {
	data, err := readLimited(string(f), connectionFileLimit)
	var name string
	if err != nil || json.Unmarshal(data, &name) != nil {
		return ""
	}
	return name
}

func (f lastClusterFile) Remember(name string) {
	if name == "" || f.Last() == name {
		return
	}
	data, _ := json.Marshal(name)
	_ = atomicFile(string(f), data)
}

func loadConnectionProfiles() (map[string]connectionProfile, error) {
	profiles, err := readConnectionProfiles(connectionProfilesPath())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]connectionProfile{}, nil
	}
	return profiles, err
}

func readConnectionProfiles(path string) (map[string]connectionProfile, error) {
	data, err := readLimited(path, connectionFileLimit)
	if err != nil {
		return nil, err
	}
	var profiles map[string]connectionProfile
	if err := json.Unmarshal(data, &profiles); err != nil {
		return nil, fmt.Errorf("saved clusters: %w", err)
	}
	if profiles == nil {
		return nil, errors.New("saved clusters must be a JSON object")
	}
	return profiles, nil
}

func saveConnectionProfiles(profiles map[string]connectionProfile) error {
	data, err := json.MarshalIndent(profiles, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > connectionFileLimit {
		return errors.New("saved clusters exceed the file size limit")
	}
	return atomicFile(connectionProfilesPath(), data)
}

func (o *options) selectConnection(p connectionProfile) error {
	if o.config == "" && p.PromptPassword {
		return errProfilePassword
	}
	if err := o.setBrokers(strings.Join(p.Brokers, ",")); err != nil {
		return err
	}
	if o.config == "" {
		o.config, o.security = p.ClientConfig, p.Security
	}
	o.setCachePolicy()
	return nil
}

func (o options) connectionProfile(rememberPassword bool) connectionProfile {
	p := connectionProfile{Brokers: o.brokers, ClientConfig: o.config}
	if o.security != nil {
		saved := *o.security
		if saved.SASL.Mechanism != "" && !rememberPassword {
			p.PromptPassword = true
			saved.SASL.Password = ""
		}
		p.Security = &saved
	}
	return p
}

func (o *options) setCachePolicy() {
	// Cache files do not record the identity used to obtain the snapshot.
	o.noCache = o.noCacheFlag || o.config != "" || o.security != nil || o.sizeConfig != ""
}

type securityConfig struct {
	TLS                bool   `json:"tls"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify,omitempty"`
	CAFile             string `json:"ca_file"`
	CAFileOnly         bool   `json:"ca_file_only,omitempty"`
	CertFile           string `json:"cert_file"`
	KeyFile            string `json:"key_file"`
	ServerName         string `json:"server_name"`
	SASL               struct {
		Mechanism string `json:"mechanism"`
		Username  string `json:"username"`
		Password  string `json:"password"`
	} `json:"sasl"`
}

func loadSecurityConfig(path string) (*securityConfig, error) {
	data, err := readLimited(expandHome(path), connectionFileLimit)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c *securityConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("connection JSON: %w", err)
	}
	if c == nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("connection JSON must contain a single object")
	}
	return c, nil
}

func (c *securityConfig) usesTLS() bool {
	return c.TLS || c.InsecureSkipVerify || c.CAFile != "" || c.CAFileOnly || c.CertFile != "" || c.KeyFile != "" || c.ServerName != ""
}

func (c *securityConfig) tlsConfig() (*tls.Config, error) {
	if !c.usesTLS() {
		return nil, nil
	}
	t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName, InsecureSkipVerify: c.InsecureSkipVerify}
	if !c.InsecureSkipVerify && c.CAFileOnly && c.CAFile == "" {
		return nil, errors.New("ca_file_only requires a CA file")
	}
	if !c.InsecureSkipVerify && c.CAFile != "" {
		pem, err := readLimited(expandHome(c.CAFile), connectionFileLimit)
		if err != nil {
			return nil, err
		}
		if c.CAFileOnly {
			t.RootCAs = x509.NewCertPool()
		} else {
			t.RootCAs, err = x509.SystemCertPool()
			if err != nil {
				return nil, err
			}
		}
		if !t.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("CA file contains no PEM certificates")
		}
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return nil, errors.New("cert_file and key_file must be configured together")
	}
	if c.CertFile != "" {
		certPEM, err := readLimited(expandHome(c.CertFile), connectionFileLimit)
		if err != nil {
			return nil, err
		}
		keyPEM, err := readLimited(expandHome(c.KeyFile), connectionFileLimit)
		if err != nil {
			return nil, err
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, err
		}
		t.Certificates = []tls.Certificate{cert}
	}
	return t, nil
}

func (o options) kafkaOptions(path string) ([]kgo.Opt, error) {
	// ACL v0 cannot carry the resource pattern. In particular, dropping
	// that field on a prefixed delete could change the binding it matches.
	aclVersions := new(kversion.Versions)
	for _, key := range []kmsg.Key{kmsg.DescribeACLs, kmsg.CreateACLs, kmsg.DeleteACLs} {
		aclVersions.SetMaxKeyVersion(int16(key), 1)
	}
	opts := []kgo.Opt{
		kgo.SeedBrokers(o.brokers...),
		kgo.ClientID("katui"),
		kgo.DialTimeout(o.timeout),
		kgo.RequestRetries(0),
		kgo.MinVersions(aclVersions),
		kgo.RequestTimeoutOverhead(o.timeout),
	}
	c := o.security
	// All clients, including the reader's reconnects and short-lived producers,
	// must use the same restricted dialer for a hosted session.
	if o.hosted != nil {
		if path != "" || c == nil || c.TLS != (o.hosted.config != nil) {
			return nil, errors.New("hosted connections require in-memory connection settings")
		}
		opts = append(opts, kgo.Dialer(o.hosted.dial))
		if !c.TLS {
			return opts, nil // Anonymous only. Never install a SASL mechanism over plaintext.
		}
		return c.withSASL(opts, true)
	}
	if path != "" {
		var err error
		c, err = loadSecurityConfig(path)
		if err != nil {
			return nil, err
		}
	}
	if c == nil {
		return opts, nil
	}
	t, err := c.tlsConfig()
	if err != nil {
		return nil, err
	}
	if t != nil {
		opts = append(opts, kgo.DialTLSConfig(t))
	}
	return c.withSASL(opts, t != nil)
}

func (c *securityConfig) withSASL(opts []kgo.Opt, tlsEnabled bool) ([]kgo.Opt, error) {
	switch strings.ToUpper(c.SASL.Mechanism) {
	case "":
		if c.SASL.Username != "" || c.SASL.Password != "" {
			return nil, errors.New("specify a SASL mechanism")
		}
	case "PLAIN":
		if !tlsEnabled {
			return nil, errors.New("SASL PLAIN requires TLS")
		}
		opts = append(opts, kgo.SASL(plain.Auth{User: c.SASL.Username, Pass: c.SASL.Password}.AsMechanism()))
	case "SCRAM-SHA-256":
		opts = append(opts, kgo.SASL(scram.Auth{User: c.SASL.Username, Pass: c.SASL.Password}.AsSha256Mechanism()))
	case "SCRAM-SHA-512":
		opts = append(opts, kgo.SASL(scram.Auth{User: c.SASL.Username, Pass: c.SASL.Password}.AsSha512Mechanism()))
	default:
		return nil, errors.New("unsupported SASL mechanism")
	}
	return opts, nil
}

func (o options) kafka(path string) (*kgo.Client, error) {
	opts, err := o.kafkaOptions(path)
	if err != nil {
		return nil, err
	}
	return kgo.NewClient(opts...)
}

func (b *broker) skipsTLSVerification() bool {
	if b.client == nil {
		return false
	}
	config, _ := b.client.OptValue(kgo.DialTLSConfig).(*tls.Config)
	return config != nil && config.InsecureSkipVerify
}
