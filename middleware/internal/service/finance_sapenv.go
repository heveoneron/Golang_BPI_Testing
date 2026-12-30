package service

import (
	"context"
	"net/url"
	"os"
	"sort"
	"strings"

	"golang-bpi-testing/internal/repository"
)

// SAPEnvironment adalah konfigurasi tenant SAP yang aktif (host & company code).
type SAPEnvironment struct {
	BaseURLs     []repository.SAPBaseURLUsage `json:"base_urls"`
	AllowedHosts []string                     `json:"allowed_hosts"`
	CompanyCode  string                       `json:"company_code"`
	// FieldMapping adalah kandidat field response SAP efektif per env FIN_<GROUP>_FIELD_<NAME>.
	FieldMapping map[string][]string `json:"field_mapping"`
}

func allowedSAPHosts() []string {
	seen := map[string]struct{}{}
	for h := range envSet("FIN_SAP_ALLOWED_HOSTS", "my445160-api.s4hana.cloud.sap,my446174-api.s4hana.cloud.sap,my448516-api.s4hana.cloud.sap") {
		seen[strings.ToLower(h)] = struct{}{}
	}
	if rawSAP := strings.TrimSpace(os.Getenv("SAP_BASE_URL")); rawSAP != "" && !strings.EqualFold(rawSAP, "MOCK") {
		if u, err := url.Parse(rawSAP); err == nil && strings.EqualFold(u.Scheme, "https") && u.Host != "" {
			seen[strings.ToLower(u.Host)] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// NormalizeSAPBaseURL memvalidasi base URL: "MOCK" atau https://<host di FIN_SAP_ALLOWED_HOSTS / SAP_BASE_URL> tanpa path.
// Daftar host dibatasi karena kredensial SAP dikirim ke base URL ini; '*' di FIN_SAP_ALLOWED_HOSTS mengizinkan semua host https://.
func NormalizeSAPBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.EqualFold(raw, "MOCK") {
		return "MOCK", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.User != nil {
		return "", newValidation("base_url must be https://<host> without a path, or MOCK")
	}
	host := strings.ToLower(u.Host)
	for _, h := range allowedSAPHosts() {
		if h == "*" || host == h {
			return "https://" + host, nil
		}
	}
	return "", newValidation("host " + host + " is not in FIN_SAP_ALLOWED_HOSTS")
}

// GetSAPEnvironment menampilkan base URL yang sedang dipakai endpoint SAP.
func (f *FinanceService) GetSAPEnvironment(ctx context.Context) (*SAPEnvironment, error) {
	usage, err := f.PGRepo.ListSAPBaseURLs(ctx)
	if err != nil {
		return nil, err
	}
	return &SAPEnvironment{BaseURLs: usage, AllowedHosts: allowedSAPHosts(), CompanyCode: DefaultCompanyCode(), FieldMapping: SAPFieldMapping()}, nil
}

// SetSAPBaseURL memindahkan seluruh endpoint SAP ke tenant lain (misal my445160 <-> my446174).
func (f *FinanceService) SetSAPBaseURL(ctx context.Context, baseURL string, includeMock bool) (int64, error) {
	clean, err := NormalizeSAPBaseURL(baseURL)
	if err != nil {
		return 0, err
	}
	return f.PGRepo.SetSAPBaseURL(ctx, clean, includeMock)
}
