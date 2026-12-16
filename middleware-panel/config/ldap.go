package config

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
)

var (
	ErrLDAPDisabled           = errors.New("LDAP authentication is disabled")
	ErrLDAPUnavailable        = errors.New("Gagal terhubung ke server LDAP. Silakan hubungi administrator.")
	ErrLDAPInvalidCredentials = errors.New("Email/username atau password LDAP salah.")
	ErrLDAPUserNotFound       = errors.New("Akun tidak ditemukan di OU/Base DN LDAP yang diizinkan.")
)

// LDAPConfig holds LDAP/Active Directory authentication settings loaded from environment variables.
type LDAPConfig struct {
	Enabled          bool
	Host             string
	Port             int
	UseSSL           bool
	UseTLS           bool
	InsecureSkipTLS  bool
	Timeout          time.Duration
	BindDN           string
	BindPassword     string
	BaseDN           string
	AccountSuffix    string
	DirectBind       bool
	AccountAttribute string
	UPNAttribute     string
	EmailAttribute   string
	NameAttribute    string
	DefaultRole      string
	AdminAccounts    []string
	AllowLocalLogin  bool
}

// LDAPUserInfo represents authenticated user attributes retrieved from LDAP.
type LDAPUserInfo struct {
	DN          string
	AccountName string
	UPN         string
	Email       string
	FullName    string
}

// LDAPAuthenticator abstracts LDAP credential verification for production and unit testing.
type LDAPAuthenticator interface {
	Config() LDAPConfig
	Authenticate(username, password string) (*LDAPUserInfo, error)
}

// LDAPDialer creates an ldap.Client connection from LDAPConfig.
type LDAPDialer func(cfg LDAPConfig) (ldap.Client, error)

type ldapAuthenticator struct {
	cfg    LDAPConfig
	dialer LDAPDialer
}

// LoadLDAPConfigFromEnv reads all LDAP_* environment variables with safe defaults.
func LoadLDAPConfigFromEnv() LDAPConfig {
	useSSL := parseEnvBool("LDAP_USE_SSL", false)
	defaultPort := 389
	if useSSL {
		defaultPort = 636
	}

	port := parseEnvInt("LDAP_PORT", defaultPort)
	timeoutSec := parseEnvInt("LDAP_TIMEOUT", 5)
	if timeoutSec <= 0 {
		timeoutSec = 5
	}

	bindDN := strings.TrimSpace(os.Getenv("LDAP_BIND_DN"))
	directBindDefault := bindDN == ""

	defaultRole := strings.ToLower(strings.TrimSpace(os.Getenv("LDAP_DEFAULT_ROLE")))
	if defaultRole == "" {
		defaultRole = "guest"
	}

	var admins []string
	for _, raw := range strings.Split(os.Getenv("LDAP_ADMIN_ACCOUNTS"), ",") {
		cleaned := strings.ToLower(strings.TrimSpace(raw))
		if cleaned != "" {
			admins = append(admins, cleaned)
		}
	}

	return LDAPConfig{
		Enabled:          parseEnvBool("LDAP_ENABLED", false),
		Host:             strings.TrimSpace(os.Getenv("LDAP_HOST")),
		Port:             port,
		UseSSL:           useSSL,
		UseTLS:           parseEnvBool("LDAP_USE_TLS", false),
		InsecureSkipTLS:  parseEnvBool("LDAP_INSECURE_SKIP_VERIFY", false),
		Timeout:          time.Duration(timeoutSec) * time.Second,
		BindDN:           bindDN,
		BindPassword:     os.Getenv("LDAP_BIND_PASSWORD"),
		BaseDN:           strings.TrimSpace(strings.Trim(os.Getenv("LDAP_BASE_DN"), `"`)),
		AccountSuffix:    strings.TrimSpace(strings.TrimPrefix(os.Getenv("LDAP_ACCOUNT_SUFFIX"), "@")),
		DirectBind:       parseEnvBool("LDAP_DIRECT_BIND", directBindDefault),
		AccountAttribute: envOrDefault("LDAP_ACCOUNT_ATTRIBUTE", "sAMAccountName"),
		UPNAttribute:     envOrDefault("LDAP_UPN_ATTRIBUTE", "userPrincipalName"),
		EmailAttribute:   envOrDefault("LDAP_EMAIL_ATTRIBUTE", "mail"),
		NameAttribute:    envOrDefault("LDAP_NAME_ATTRIBUTE", "displayName"),
		DefaultRole:      defaultRole,
		AdminAccounts:    admins,
		AllowLocalLogin:  parseEnvBool("LDAP_ALLOW_LOCAL_LOGIN", true),
	}
}

// NewLDAPAuthenticator creates an LDAPAuthenticator using environment configuration.
func NewLDAPAuthenticator() LDAPAuthenticator {
	return NewLDAPAuthenticatorWithConfig(LoadLDAPConfigFromEnv(), defaultLDAPDialer)
}

// NewLDAPAuthenticatorWithConfig creates an LDAPAuthenticator with explicit config and dialer.
func NewLDAPAuthenticatorWithConfig(cfg LDAPConfig, dialer LDAPDialer) LDAPAuthenticator {
	if dialer == nil {
		dialer = defaultLDAPDialer
	}
	return &ldapAuthenticator{
		cfg:    cfg,
		dialer: dialer,
	}
}

func (a *ldapAuthenticator) Config() LDAPConfig {
	return a.cfg
}

// IsAdminAccount checks whether any of the user's identifiers are listed in LDAP_ADMIN_ACCOUNTS.
func (c LDAPConfig) IsAdminAccount(identifiers ...string) bool {
	if len(c.AdminAccounts) == 0 {
		return false
	}
	adminSet := make(map[string]struct{}, len(c.AdminAccounts))
	for _, adm := range c.AdminAccounts {
		adminSet[strings.ToLower(strings.TrimSpace(adm))] = struct{}{}
	}
	for _, id := range identifiers {
		if v := strings.ToLower(strings.TrimSpace(id)); v != "" {
			if _, ok := adminSet[v]; ok {
				return true
			}
		}
	}
	return false
}

// Authenticate verifies username/email and password against the configured LDAP/AD server.
func (a *ldapAuthenticator) Authenticate(username, password string) (*LDAPUserInfo, error) {
	cfg := a.cfg
	if !cfg.Enabled {
		return nil, ErrLDAPDisabled
	}

	rawInput := strings.TrimSpace(username)
	if rawInput == "" || password == "" {
		return nil, ErrLDAPInvalidCredentials
	}
	if cfg.Host == "" {
		return nil, ErrLDAPUnavailable
	}

	conn, err := a.dialer(cfg)
	if err != nil {
		log.Printf("[LDAP] Gagal koneksi ke %s:%d: %v", cfg.Host, cfg.Port, err)
		return nil, ErrLDAPUnavailable
	}
	defer conn.Close()

	shortUser := extractShortAccount(rawInput)
	candidates := buildCandidateIdentities(rawInput, cfg.AccountSuffix)

	// Service-account bind + search + user DN bind when BindDN is configured and DirectBind is off.
	if cfg.BindDN != "" && !cfg.DirectBind {
		return a.authenticateViaServiceBind(conn, cfg, rawInput, shortUser, candidates, password)
	}

	// Direct bind flow (default for AD with empty LDAP_BIND_DN).
	boundIdentity := ""
	var lastBindErr error
	for _, candidate := range candidates {
		err = conn.Bind(candidate, password)
		if err == nil {
			boundIdentity = candidate
			break
		}
		lastBindErr = err
		if !isInvalidCredentialsError(err) {
			log.Printf("[LDAP] Error saat bind ke %s (%s): %v", cfg.Host, candidate, err)
			return nil, ErrLDAPUnavailable
		}
	}

	if boundIdentity == "" {
		if lastBindErr != nil {
			log.Printf("[LDAP] Direct bind gagal untuk %s: %v", rawInput, lastBindErr)
		}
		return nil, ErrLDAPInvalidCredentials
	}

	var entry *ldap.Entry
	if cfg.BaseDN != "" {
		entry, err = a.searchUserEntry(conn, cfg, rawInput, boundIdentity, shortUser)
		if err != nil {
			if errors.Is(err, ErrLDAPUserNotFound) {
				return nil, ErrLDAPUserNotFound
			}
			// If search fails due to AD ACL restriction, still allow login using bound identity fallback.
			log.Printf("[LDAP] Warning gagal membaca atribut user %s di %s: %v", boundIdentity, cfg.BaseDN, err)
		}
	}

	return resolveLDAPUserInfo(cfg, entry, rawInput, boundIdentity, shortUser), nil
}

func (a *ldapAuthenticator) authenticateViaServiceBind(
	conn ldap.Client,
	cfg LDAPConfig,
	rawInput, shortUser string,
	candidates []string,
	password string,
) (*LDAPUserInfo, error) {
	if err := conn.Bind(cfg.BindDN, cfg.BindPassword); err != nil {
		log.Printf("[LDAP] Service bind gagal (%s): %v", cfg.BindDN, err)
		return nil, ErrLDAPUnavailable
	}

	searchVals := append([]string{rawInput, shortUser}, candidates...)
	entry, err := a.searchUserEntry(conn, cfg, searchVals...)
	if err != nil {
		return nil, err
	}

	if err := conn.Bind(entry.DN, password); err != nil {
		if isInvalidCredentialsError(err) {
			return nil, ErrLDAPInvalidCredentials
		}
		log.Printf("[LDAP] User DN bind gagal (%s): %v", entry.DN, err)
		return nil, ErrLDAPUnavailable
	}

	return resolveLDAPUserInfo(cfg, entry, rawInput, entry.DN, shortUser), nil
}

func (a *ldapAuthenticator) searchUserEntry(conn ldap.Client, cfg LDAPConfig, identifiers ...string) (*ldap.Entry, error) {
	filter := buildSearchFilter(cfg, identifiers...)
	if filter == "" {
		return nil, ErrLDAPUserNotFound
	}

	attrs := uniqueNonEmpty(
		"dn",
		cfg.AccountAttribute,
		cfg.UPNAttribute,
		cfg.EmailAttribute,
		cfg.NameAttribute,
		"cn",
	)

	req := ldap.NewSearchRequest(
		cfg.BaseDN,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		1,
		int(cfg.Timeout.Seconds()),
		false,
		filter,
		attrs,
		nil,
	)

	res, err := conn.Search(req)
	if err != nil {
		return nil, err
	}
	if res == nil || len(res.Entries) == 0 {
		return nil, ErrLDAPUserNotFound
	}
	return res.Entries[0], nil
}

func defaultLDAPDialer(cfg LDAPConfig) (ldap.Client, error) {
	scheme := "ldap"
	if cfg.UseSSL {
		scheme = "ldaps"
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	ldapURL := fmt.Sprintf("%s://%s", scheme, addr)

	dialOpts := []ldap.DialOpt{
		ldap.DialWithDialer(&net.Dialer{Timeout: cfg.Timeout}),
	}
	if cfg.UseSSL {
		dialOpts = append(dialOpts, ldap.DialWithTLSConfig(&tls.Config{
			ServerName:         cfg.Host,
			InsecureSkipVerify: cfg.InsecureSkipTLS,
		}))
	}

	conn, err := ldap.DialURL(ldapURL, dialOpts...)
	if err != nil {
		return nil, err
	}
	conn.SetTimeout(cfg.Timeout)

	if !cfg.UseSSL && cfg.UseTLS {
		if err := conn.StartTLS(&tls.Config{
			ServerName:         cfg.Host,
			InsecureSkipVerify: cfg.InsecureSkipTLS,
		}); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}

	return conn, nil
}

func extractShortAccount(input string) string {
	trimmed := strings.TrimSpace(input)
	if idx := strings.Index(trimmed, "@"); idx > 0 {
		return trimmed[:idx]
	}
	if idx := strings.Index(trimmed, `\`); idx >= 0 && idx+1 < len(trimmed) {
		return trimmed[idx+1:]
	}
	return trimmed
}

func buildCandidateIdentities(input, suffix string) []string {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil
	}
	if strings.Contains(trimmed, "@") || strings.Contains(trimmed, `\`) {
		return []string{trimmed}
	}
	if suffix != "" {
		return uniqueNonEmpty(trimmed+"@"+suffix, trimmed)
	}
	return []string{trimmed}
}

func buildSearchFilter(cfg LDAPConfig, values ...string) string {
	attrs := uniqueNonEmpty(cfg.AccountAttribute, cfg.UPNAttribute, cfg.EmailAttribute)
	vals := uniqueNonEmpty(values...)
	if len(attrs) == 0 || len(vals) == 0 {
		return ""
	}

	var clauses []string
	for _, attr := range attrs {
		for _, val := range vals {
			clauses = append(clauses, fmt.Sprintf("(%s=%s)", attr, ldap.EscapeFilter(val)))
		}
	}
	if len(clauses) == 1 {
		return clauses[0]
	}
	return "(|" + strings.Join(clauses, "") + ")"
}

func resolveLDAPUserInfo(cfg LDAPConfig, entry *ldap.Entry, rawInput, boundIdentity, shortUser string) *LDAPUserInfo {
	info := &LDAPUserInfo{}
	if entry != nil {
		info.DN = entry.DN
		info.AccountName = strings.TrimSpace(entry.GetAttributeValue(cfg.AccountAttribute))
		info.UPN = strings.TrimSpace(entry.GetAttributeValue(cfg.UPNAttribute))
		info.Email = strings.TrimSpace(entry.GetAttributeValue(cfg.EmailAttribute))
		info.FullName = strings.TrimSpace(entry.GetAttributeValue(cfg.NameAttribute))
		if info.FullName == "" {
			info.FullName = strings.TrimSpace(entry.GetAttributeValue("cn"))
		}
	}

	if info.AccountName == "" {
		if shortUser != "" {
			info.AccountName = shortUser
		} else {
			info.AccountName = rawInput
		}
	}
	if info.UPN == "" && strings.Contains(boundIdentity, "@") {
		info.UPN = boundIdentity
	}
	if info.Email == "" {
		switch {
		case strings.Contains(info.UPN, "@"):
			info.Email = info.UPN
		case strings.Contains(rawInput, "@"):
			info.Email = rawInput
		case cfg.AccountSuffix != "" && info.AccountName != "":
			info.Email = info.AccountName + "@" + cfg.AccountSuffix
		}
	}
	if info.FullName == "" {
		info.FullName = info.AccountName
	}

	return info
}

func isInvalidCredentialsError(err error) bool {
	if err == nil {
		return false
	}
	return ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials)
}

func uniqueNonEmpty(items ...string) []string {
	var out []string
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseEnvBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func parseEnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
