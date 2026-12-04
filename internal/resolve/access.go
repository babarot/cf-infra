package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/babarot/cf-infra/internal/cf"
)

// Account is an account the token can see.
type Account struct {
	ID   string
	Name string
}

// Accounts lists the accounts the token can see.
func Accounts(ctx context.Context, c *cf.Client) ([]Account, error) {
	return named[Account](ctx, c, "accounts", "an account", func(id, name string) Account { return Account{ID: id, Name: name} })
}

// FindAccount picks the account a manifest names. An empty name picks the
// only account the token sees.
func FindAccount(accounts []Account, name string) (Account, error) {
	if name == "" {
		if len(accounts) == 1 {
			return accounts[0], nil
		}
		return Account{}, fmt.Errorf("the token can see %d accounts; write metadata.account", len(accounts))
	}
	var found []Account
	for _, a := range accounts {
		if a.Name == name {
			found = append(found, a)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Account{}, fmt.Errorf("account %s does not exist, or the token cannot see it", name)
	}
	return Account{}, fmt.Errorf("%d accounts are named %s", len(found), name)
}

// ServiceToken is an Access service token.
type ServiceToken struct {
	ID   string
	Name string
}

// ServiceTokens lists an account's Access service tokens.
func ServiceTokens(ctx context.Context, c *cf.Client, accountID string) ([]ServiceToken, error) {
	return named[ServiceToken](ctx, c, "accounts/"+accountID+"/access/service_tokens", "a service token", func(id, name string) ServiceToken { return ServiceToken{ID: id, Name: name} })
}

// FindServiceToken picks the service token a policy names.
func FindServiceToken(tokens []ServiceToken, name string) (ServiceToken, error) {
	var found []ServiceToken
	for _, t := range tokens {
		if t.Name == name {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return ServiceToken{}, fmt.Errorf("service token %s does not exist, or the token cannot see it", name)
	}
	return ServiceToken{}, fmt.Errorf("%d service tokens are named %s", len(found), name)
}

func named[T any](ctx context.Context, c *cf.Client, path, what string, mk func(id, name string) T) ([]T, error) {
	items, err := c.List(ctx, path, url.Values{})
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(items))
	for _, raw := range items {
		var j struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, fmt.Errorf("%s cannot be read: %w", what, err)
		}
		out = append(out, mk(j.ID, j.Name))
	}
	return out, nil
}
