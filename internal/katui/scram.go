package katui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

const scramDefaultIterations = 8192

var errSCRAMRequiresTLS = errors.New("a TLS connection is required to add or rotate SCRAM credentials")

type scramCredential struct {
	user       string
	mechanism  kadm.ScramMechanism
	iterations int32
}

func (c scramCredential) supported() bool {
	return c.mechanism == kadm.ScramSha256 || c.mechanism == kadm.ScramSha512
}

type scramOperation string

const (
	scramAdd    scramOperation = "Add credential"
	scramRotate scramOperation = "Rotate password"
	scramRevoke scramOperation = "Revoke credential"
)

type scramPlan struct {
	cluster   string
	operation scramOperation
	target    scramCredential
}

func (b *broker) scramUsesTLS() bool {
	if b.client == nil {
		return false
	}
	enabled, _ := b.client.OptValue(kgo.DialTLS).(bool)
	return enabled
}

func (b *broker) listSCRAMCredentials(ctx context.Context) ([]scramCredential, error) {
	users, err := b.admin.DescribeUserSCRAMs(ctx)
	if err != nil {
		return nil, err
	}
	if err := users.Error(); err != nil {
		return nil, err
	}
	var rows []scramCredential
	for _, user := range users {
		for _, credential := range user.CredInfos {
			rows = append(rows, scramCredential{user.User, credential.Mechanism, credential.Iterations})
		}
	}
	slices.SortFunc(rows, func(a, b scramCredential) int {
		return cmp.Or(strings.Compare(a.user, b.user), cmp.Compare(a.mechanism, b.mechanism))
	})
	return rows, nil
}

func (b *broker) checkSCRAMTarget(ctx context.Context, p scramPlan) error {
	users, err := b.admin.DescribeUserSCRAMs(ctx, p.target.user)
	if err != nil {
		return err
	}
	current, ok := users[p.target.user]
	if !ok {
		return errors.New("Kafka omitted the requested SCRAM user")
	}
	if current.Err != nil && !errors.Is(current.Err, kerr.ResourceNotFound) {
		return current.Err
	}
	for _, credential := range current.CredInfos {
		if credential.Mechanism != p.target.mechanism {
			continue
		}
		if p.operation == scramAdd {
			return errors.New("this mechanism already has a password for that user; refresh the list and use Rotate password")
		}
		if p.target.iterations != credential.Iterations {
			return errors.New("the credential's iteration count changed; refresh and review again")
		}
		return nil
	}
	if p.operation != scramAdd {
		return errors.New("the selected credential is gone; refresh the list")
	}
	return nil
}

func (b *broker) prepareSCRAM(ctx context.Context, operation scramOperation, target scramCredential) (scramPlan, error) {
	if (operation == scramAdd || operation == scramRotate) && !b.scramUsesTLS() {
		return scramPlan{}, errSCRAMRequiresTLS
	}
	if strings.TrimSpace(target.user) == "" {
		return scramPlan{}, errors.New("enter the Kafka username")
	}
	if !target.supported() {
		return scramPlan{}, errors.New("choose SCRAM-SHA-256 or SCRAM-SHA-512")
	}
	cluster, _, err := b.metadataBroker(ctx)
	if err != nil {
		return scramPlan{}, err
	}
	plan := scramPlan{cluster: cluster, operation: operation, target: target}
	return plan, b.checkSCRAMTarget(ctx, plan)
}

func (b *broker) applySCRAM(ctx context.Context, p scramPlan, password string) (bool, error) {
	if b.disableAdmin {
		return false, errors.New("Administration is disabled. Start katui-web with --enable-admin.")
	}
	var deletion []kadm.DeleteSCRAM
	var upsert []kadm.UpsertSCRAM
	switch p.operation {
	case scramAdd, scramRotate:
		// The upsert sends password-equivalent material, even with SCRAM authentication.
		if !b.scramUsesTLS() {
			return false, errSCRAMRequiresTLS
		}
		if password == "" {
			return false, errors.New("enter a password")
		}
		upsert = []kadm.UpsertSCRAM{{User: p.target.user, Mechanism: p.target.mechanism, Iterations: p.target.iterations, Password: password}}
	case scramRevoke:
		deletion = []kadm.DeleteSCRAM{{User: p.target.user, Mechanism: p.target.mechanism}}
	default:
		return false, errors.New("unsupported SCRAM credential change")
	}
	cluster, _, err := b.metadataBroker(ctx)
	if err != nil {
		return false, err
	}
	if cluster != p.cluster {
		return false, errors.New("cluster identity changed; review again")
	}
	if err := b.checkSCRAMTarget(ctx, p); err != nil {
		return false, err
	}
	result, err := b.admin.AlterUserSCRAMs(ctx, deletion, upsert)
	if err != nil {
		return true, err
	}
	row, ok := result[p.target.user]
	if !ok {
		return true, fmt.Errorf("Kafka omitted the SCRAM result for %q", p.target.user)
	}
	return true, row.Err
}
