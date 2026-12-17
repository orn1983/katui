package katui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/orn1983/katui/internal/webui"
)

func (b *webBroker) Inventory(ctx context.Context, view string) (webui.Inventory, error) {
	if b.hosted != nil && b.hosted.config == nil && view != "clusters" {
		return webui.Inventory{}, errors.New("ACL and SCRAM inventories are unavailable on anonymous connections")
	}
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	result := webui.Inventory{Rows: [][]string{}}
	switch view {
	case "clusters":
		cluster, _, err := b.metadataBroker(ctx)
		if err != nil {
			return result, err
		}
		transport := "Plaintext"
		if b.scramUsesTLS() {
			transport = "TLS"
		}
		if b.skipsTLSVerification() {
			transport = "TLS (verification off)"
		}
		result.Columns = []string{"Setting", "Value"}
		result.Rows = [][]string{{"Cluster ID", cluster}, {"Bootstrap servers", strings.Join(b.brokers, ", ")}, {"Transport", transport}}
		if b.profileName != "" {
			result.Rows = append(result.Rows, []string{"Profile", b.profileName})
		}
	case "acls":
		bindings, err := b.listACLs(ctx)
		if err != nil {
			return result, err
		}
		slices.SortFunc(bindings, compareACL)
		result.Columns = []string{"Principal", "Resource type", "Resource", "Pattern", "Host", "Operation", "Permission"}
		for _, binding := range bindings {
			result.Rows = append(result.Rows, []string{binding.principal, binding.kind.String(), binding.resource,
				binding.pattern.String(), binding.host, aclOperationName(binding.operation), binding.permission.String()})
		}
	case "scram":
		users, err := b.listSCRAMCredentials(ctx)
		if err != nil {
			return result, err
		}
		result.Columns = []string{"Username", "Mechanism", "Iterations"}
		for _, user := range users {
			result.Rows = append(result.Rows, []string{user.user, user.mechanism.String(), strconv.Itoa(int(user.iterations))})
		}
	default:
		return result, errors.New("unknown inventory")
	}
	return result, nil
}
