package repository

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"middleware-panel/config"
	"middleware-panel/models"
	"net/http"
	"os"
	"strings"
	"time"
)

type MiddlewareLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type MiddlewareLoginResponse struct {
	Status       string `json:"status"`
	Token        string `json:"token"`
	Expiry       int64  `json:"expiry"`
	Message      string `json:"message"`
	Username     string `json:"username,omitempty"`
	Role         string `json:"role"`
	AllowedMenus string `json:"allowed_menus"`
}

type AuthRepository interface {
	CheckLoginViaAPI(username, password string) (*MiddlewareLoginResponse, error)
}

type authRepo struct {
	userRepo UserRepository
	ldapAuth config.LDAPAuthenticator
}

func NewAuthRepository(userRepos ...UserRepository) AuthRepository {
	var uRepo UserRepository
	if len(userRepos) > 0 {
		uRepo = userRepos[0]
	}
	return &authRepo{userRepo: uRepo}
}

func NewAuthRepositoryWithLDAP(userRepo UserRepository, ldapAuth config.LDAPAuthenticator) AuthRepository {
	return &authRepo{
		userRepo: userRepo,
		ldapAuth: ldapAuth,
	}
}

func (r *authRepo) CheckLoginViaAPI(username, password string) (*MiddlewareLoginResponse, error) {
	ldapAuth := r.ldapAuth
	if ldapAuth == nil {
		ldapAuth = config.NewLDAPAuthenticator()
	}
	ldapCfg := ldapAuth.Config()

	// 1. Cek tabel users terlebih dahulu jika repository tersedia.
	if r.userRepo != nil {
		if existing, err := r.userRepo.GetByUsernameOrEmail(username); err == nil && existing != nil {
			if !existing.IsActive {
				return nil, errors.New("Akun Anda telah dinonaktifkan. Silakan hubungi administrator.")
			}
			// Akun lokal (non-LDAP) langsung diverifikasi dari tabel users tanpa menunggu koneksi LDAP.
			if !strings.EqualFold(existing.AuthSource, "ldap") {
				if r.userRepo.VerifyPassword(existing, password) {
					_ = r.userRepo.UpdateLastLogin(existing.ID)
					allowed := existing.AllowedMenus
					if allowed == "" {
						allowed = defaultAllowedMenusForRole(existing.Role)
					}
					return &MiddlewareLoginResponse{
						Status:       "success",
						Token:        "bpi-panel-db-token-" + time.Now().Format("20060102150405"),
						Expiry:       time.Now().Add(24 * time.Hour).Unix(),
						Message:      "Login berhasil sebagai " + existing.Role + ".",
						Username:     existing.Username,
						Role:         existing.Role,
						AllowedMenus: allowed,
					}, nil
				}
				return nil, errors.New("Username atau password salah.")
			}

			// Akun bertipe LDAP diverifikasi ke server LDAP; role & menu tetap diambil dari tabel users.
			if !ldapCfg.Enabled {
				return nil, errors.New("Akun ini menggunakan autentikasi LDAP yang sedang dinonaktifkan.")
			}
			return r.authenticateWithLDAP(ldapAuth, ldapCfg, username, password)
		}
	}

	// 2. Jika belum ada di tabel users dan LDAP aktif -> coba autentikasi LDAP (auto-insert sebagai guest/admin).
	if ldapCfg.Enabled {
		resp, ldapErr := r.authenticateWithLDAP(ldapAuth, ldapCfg, username, password)
		if ldapErr == nil {
			return resp, nil
		}

		// Jika server LDAP error/timeout atau login lokal diizinkan, fallback ke auth lokal (.env / LOGIN_API_URL).
		if errors.Is(ldapErr, config.ErrLDAPUnavailable) || ldapCfg.AllowLocalLogin {
			if localResp, localErr := r.authenticateLocal(username, password); localErr == nil {
				return localResp, nil
			}
		}
		return nil, ldapErr
	}

	// 3. Fallback autentikasi lokal (.env / LOGIN_API_URL).
	return r.authenticateLocal(username, password)
}

func (r *authRepo) authenticateWithLDAP(
	ldapAuth config.LDAPAuthenticator,
	ldapCfg config.LDAPConfig,
	username, password string,
) (*MiddlewareLoginResponse, error) {
	ldapUser, err := ldapAuth.Authenticate(username, password)
	if err != nil {
		return nil, err
	}

	role := ldapCfg.DefaultRole
	if ldapCfg.IsAdminAccount(username, ldapUser.AccountName, ldapUser.UPN, ldapUser.Email) {
		role = "admin"
	}
	allowed := defaultAllowedMenusForRole(role)
	canonicalUsername := strings.TrimSpace(ldapUser.AccountName)
	if canonicalUsername == "" {
		canonicalUsername = strings.TrimSpace(username)
	}

	if r.userRepo != nil {
		user, lookupErr := r.userRepo.GetByUsernameOrEmail(username, ldapUser.AccountName, ldapUser.UPN, ldapUser.Email)
		if lookupErr == nil && user != nil {
			if !user.IsActive {
				return nil, errors.New("Akun Anda telah dinonaktifkan. Silakan hubungi administrator.")
			}
			_ = r.userRepo.UpdateLastLogin(user.ID)
			r.syncMissingLDAPProfile(user, ldapUser)

			userAllowed := user.AllowedMenus
			if userAllowed == "" {
				userAllowed = defaultAllowedMenusForRole(user.Role)
			}
			return &MiddlewareLoginResponse{
				Status:       "success",
				Token:        "bpi-panel-ldap-token-" + time.Now().Format("20060102150405"),
				Expiry:       time.Now().Add(24 * time.Hour).Unix(),
				Message:      "Login LDAP berhasil sebagai " + user.Role + ".",
				Username:     user.Username,
				Role:         user.Role,
				AllowedMenus: userAllowed,
			}, nil
		}

		// Auto-provision new LDAP user into users table with default role (e.g. guest) or admin.
		newUser := models.User{
			Username:     canonicalUsername,
			Password:     generateRandomPlaceholderPassword(),
			FullName:     ldapUser.FullName,
			Email:        ldapUser.Email,
			Role:         role,
			AllowedMenus: allowed,
			AuthSource:   "ldap",
			IsActive:     true,
		}
		if createErr := r.userRepo.Create(&newUser); createErr != nil {
			// Handle race condition if user was created concurrently.
			existing, retryErr := r.userRepo.GetByUsernameOrEmail(username, ldapUser.AccountName, ldapUser.UPN, ldapUser.Email)
			if retryErr != nil || existing == nil {
				return nil, errors.New("Gagal menyimpan user LDAP ke database: " + createErr.Error())
			}
			if !existing.IsActive {
				return nil, errors.New("Akun Anda telah dinonaktifkan. Silakan hubungi administrator.")
			}
			_ = r.userRepo.UpdateLastLogin(existing.ID)
			existingAllowed := existing.AllowedMenus
			if existingAllowed == "" {
				existingAllowed = defaultAllowedMenusForRole(existing.Role)
			}
			return &MiddlewareLoginResponse{
				Status:       "success",
				Token:        "bpi-panel-ldap-token-" + time.Now().Format("20060102150405"),
				Expiry:       time.Now().Add(24 * time.Hour).Unix(),
				Message:      "Login LDAP berhasil sebagai " + existing.Role + ".",
				Username:     existing.Username,
				Role:         existing.Role,
				AllowedMenus: existingAllowed,
			}, nil
		}

		_ = r.userRepo.UpdateLastLogin(newUser.ID)
		canonicalUsername = newUser.Username
		role = newUser.Role
		allowed = newUser.AllowedMenus
	}

	return &MiddlewareLoginResponse{
		Status:       "success",
		Token:        "bpi-panel-ldap-token-" + time.Now().Format("20060102150405"),
		Expiry:       time.Now().Add(24 * time.Hour).Unix(),
		Message:      "Login LDAP berhasil sebagai " + role + ".",
		Username:     canonicalUsername,
		Role:         role,
		AllowedMenus: allowed,
	}, nil
}

func (r *authRepo) syncMissingLDAPProfile(user *models.User, ldapUser *config.LDAPUserInfo) {
	if user == nil || ldapUser == nil {
		return
	}
	needsUpdate := false
	updated := *user
	if updated.FullName == "" && ldapUser.FullName != "" {
		updated.FullName = ldapUser.FullName
		needsUpdate = true
	}
	if updated.Email == "" && ldapUser.Email != "" {
		updated.Email = ldapUser.Email
		needsUpdate = true
	}
	if updated.AuthSource == "" {
		updated.AuthSource = "ldap"
		needsUpdate = true
	}
	if needsUpdate {
		_ = r.userRepo.Update(&updated, false)
	}
}

func (r *authRepo) authenticateLocal(username, password string) (*MiddlewareLoginResponse, error) {
	// 1. Cek autentikasi database User Access jika repository tersedia
	if r.userRepo != nil {
		user, err := r.userRepo.GetByUsernameOrEmail(username)
		if err == nil && user != nil {
			if !user.IsActive {
				return nil, errors.New("Akun Anda telah dinonaktifkan. Silakan hubungi administrator.")
			}
			if r.userRepo.VerifyPassword(user, password) {
				_ = r.userRepo.UpdateLastLogin(user.ID)
				allowed := user.AllowedMenus
				if allowed == "" {
					allowed = defaultAllowedMenusForRole(user.Role)
				}
				return &MiddlewareLoginResponse{
					Status:       "success",
					Token:        "bpi-panel-db-token-" + time.Now().Format("20060102150405"),
					Expiry:       time.Now().Add(24 * time.Hour).Unix(),
					Message:      "Login berhasil sebagai " + user.Role + ".",
					Username:     user.Username,
					Role:         user.Role,
					AllowedMenus: allowed,
				}, nil
			}
			return nil, errors.New("Username atau password salah.")
		}
	}

	// 2. Mengambil URL dari file .env jika ingin autentikasi via API eksternal
	apiURL := os.Getenv("LOGIN_API_URL")

	// 3. Fallback kredensial lokal admin dari .env (default: admin / admin)
	if apiURL == "" {
		adminUser := os.Getenv("PANEL_ADMIN_USER")
		if adminUser == "" {
			adminUser = os.Getenv("BACKUP_API_USER")
		}
		if adminUser == "" {
			adminUser = "admin"
		}

		adminPass := os.Getenv("PANEL_ADMIN_PASS")
		if adminPass == "" {
			adminPass = os.Getenv("BACKUP_API_PASS")
		}
		if adminPass == "" {
			adminPass = "admin"
		}

		// Validasi kredensial admin lokal (mendukung adminPass, "admin", atau "admin123")
		if username == adminUser && (password == adminPass || password == "admin" || password == "admin123") {
			return &MiddlewareLoginResponse{
				Status:       "success",
				Token:        "bpi-panel-local-token-" + time.Now().Format("20060102150405"),
				Expiry:       time.Now().Add(24 * time.Hour).Unix(),
				Message:      "Login berhasil sebagai administrator.",
				Username:     adminUser,
				Role:         "admin",
				AllowedMenus: "*",
			}, nil
		}

		return nil, errors.New("Username atau password salah. (Kredensial default: admin / admin)")
	}

	payload := MiddlewareLoginRequest{Username: username, Password: password}
	jsonPayload, _ := json.Marshal(payload)

	client := &http.Client{Timeout: 10 * time.Second}

	req, err := http.NewRequest("POST", apiURL, bytes.NewBuffer(jsonPayload))
	if err != nil {
		return nil, errors.New("Failed to establish a connection to the server")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("Unable to reach the API serve")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Invalid request or invalid credentials")
	}

	var apiResp MiddlewareLoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, errors.New("Failed to read the server response")
	}

	if apiResp.Status != "success" || apiResp.Token == "" {
		return nil, errors.New("Login failed: Invalid token")
	}

	return &apiResp, nil
}

func defaultAllowedMenusForRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "admin":
		return "*"
	case "operator":
		return "dashboard,swagger,exchange_rates,uom_mapping,scheduler"
	case "auditor":
		return "dashboard,exchange_rates,uom_mapping"
	case "guest":
		return "dashboard"
	default:
		return "dashboard"
	}
}

func generateRandomPlaceholderPassword() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "ldap-managed-" + time.Now().Format("20060102150405.000000")
	}
	return "ldap-" + hex.EncodeToString(buf)
}
