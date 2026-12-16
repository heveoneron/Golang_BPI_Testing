package config

import (
	"errors"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
)

type mockLDAPClient struct {
	ldap.Client
	bindFn   func(username, password string) error
	searchFn func(searchRequest *ldap.SearchRequest) (*ldap.SearchResult, error)
}

func (m *mockLDAPClient) Close() error { return nil }

func (m *mockLDAPClient) Bind(username, password string) error {
	if m.bindFn != nil {
		return m.bindFn(username, password)
	}
	return nil
}

func (m *mockLDAPClient) Search(searchRequest *ldap.SearchRequest) (*ldap.SearchResult, error) {
	if m.searchFn != nil {
		return m.searchFn(searchRequest)
	}
	return &ldap.SearchResult{}, nil
}

func TestLoadLDAPConfigFromEnv(t *testing.T) {
	t.Setenv("LDAP_ENABLED", "true")
	t.Setenv("LDAP_HOST", "192.168.214.100")
	t.Setenv("LDAP_PORT", "389")
	t.Setenv("LDAP_USE_SSL", "false")
	t.Setenv("LDAP_USE_TLS", "false")
	t.Setenv("LDAP_TIMEOUT", "5")
	t.Setenv("LDAP_BIND_DN", "")
	t.Setenv("LDAP_BIND_PASSWORD", "")
	t.Setenv("LDAP_BASE_DN", `"OU=PTBPI,DC=ptbpi,DC=co,DC=id"`)
	t.Setenv("LDAP_ACCOUNT_SUFFIX", "ptbpi.co.id")
	t.Setenv("LDAP_DIRECT_BIND", "true")
	t.Setenv("LDAP_ACCOUNT_ATTRIBUTE", "sAMAccountName")
	t.Setenv("LDAP_UPN_ATTRIBUTE", "userPrincipalName")
	t.Setenv("LDAP_EMAIL_ATTRIBUTE", "mail")
	t.Setenv("LDAP_NAME_ATTRIBUTE", "displayName")
	t.Setenv("LDAP_DEFAULT_ROLE", "guest")
	t.Setenv("LDAP_ADMIN_ACCOUNTS", "pwijaya@ptbpi.co.id, pswijaya@ptbpi.co.id, pamungkas.wijaya@ptbpi.co.id")
	t.Setenv("LDAP_ALLOW_LOCAL_LOGIN", "false")

	cfg := LoadLDAPConfigFromEnv()
	if !cfg.Enabled {
		t.Fatal("expected LDAP_ENABLED=true")
	}
	if cfg.Host != "192.168.214.100" || cfg.Port != 389 {
		t.Fatalf("unexpected host/port: %s:%d", cfg.Host, cfg.Port)
	}
	if cfg.BaseDN != "OU=PTBPI,DC=ptbpi,DC=co,DC=id" {
		t.Fatalf("unexpected BaseDN: %q", cfg.BaseDN)
	}
	if cfg.DefaultRole != "guest" {
		t.Fatalf("expected default role guest, got %s", cfg.DefaultRole)
	}
	if cfg.AllowLocalLogin {
		t.Fatal("expected AllowLocalLogin=false")
	}
	if !cfg.IsAdminAccount("PWIJAYA@ptbpi.co.id") {
		t.Fatal("expected pwijaya@ptbpi.co.id to match admin accounts")
	}
	if cfg.IsAdminAccount("guest@ptbpi.co.id") {
		t.Fatal("did not expect guest@ptbpi.co.id to match admin accounts")
	}
}

func TestLDAPAuthenticator_DirectBind_Success(t *testing.T) {
	cfg := LDAPConfig{
		Enabled:          true,
		Host:             "192.168.214.100",
		Port:             389,
		Timeout:          5 * time.Second,
		BaseDN:           "OU=PTBPI,DC=ptbpi,DC=co,DC=id",
		AccountSuffix:    "ptbpi.co.id",
		DirectBind:       true,
		AccountAttribute: "sAMAccountName",
		UPNAttribute:     "userPrincipalName",
		EmailAttribute:   "mail",
		NameAttribute:    "displayName",
	}

	var boundUser string
	var searchBase string
	mockClient := &mockLDAPClient{
		bindFn: func(username, password string) error {
			boundUser = username
			if username == "budi@ptbpi.co.id" && password == "secret123" {
				return nil
			}
			return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("invalid credentials"))
		},
		searchFn: func(req *ldap.SearchRequest) (*ldap.SearchResult, error) {
			searchBase = req.BaseDN
			return &ldap.SearchResult{
				Entries: []*ldap.Entry{
					ldap.NewEntry("CN=Budi Santoso,OU=PTBPI,DC=ptbpi,DC=co,DC=id", map[string][]string{
						"sAMAccountName":    {"budi"},
						"userPrincipalName": {"budi@ptbpi.co.id"},
						"mail":              {"budi@ptbpi.co.id"},
						"displayName":       {"Budi Santoso"},
					}),
				},
			}, nil
		},
	}

	auth := NewLDAPAuthenticatorWithConfig(cfg, func(c LDAPConfig) (ldap.Client, error) {
		return mockClient, nil
	})

	// Test login with short username -> appends @ptbpi.co.id
	info, err := auth.Authenticate("budi", "secret123")
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if boundUser != "budi@ptbpi.co.id" {
		t.Fatalf("expected bind as budi@ptbpi.co.id, got %s", boundUser)
	}
	if searchBase != "OU=PTBPI,DC=ptbpi,DC=co,DC=id" {
		t.Fatalf("unexpected search base: %s", searchBase)
	}
	if info.AccountName != "budi" || info.Email != "budi@ptbpi.co.id" || info.FullName != "Budi Santoso" {
		t.Fatalf("unexpected user info: %+v", info)
	}

	// Test empty password rejected before dial/bind
	if _, err := auth.Authenticate("budi@ptbpi.co.id", ""); !errors.Is(err, ErrLDAPInvalidCredentials) {
		t.Fatalf("expected ErrLDAPInvalidCredentials on empty password, got %v", err)
	}

	// Test wrong password returns ErrLDAPInvalidCredentials
	if _, err := auth.Authenticate("budi@ptbpi.co.id", "wrong"); !errors.Is(err, ErrLDAPInvalidCredentials) {
		t.Fatalf("expected ErrLDAPInvalidCredentials on wrong password, got %v", err)
	}
}
