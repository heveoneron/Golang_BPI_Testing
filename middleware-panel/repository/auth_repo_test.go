package repository

import (
	"errors"
	"middleware-panel/config"
	"middleware-panel/models"
	"os"
	"strings"
	"testing"
	"time"
)

type stubUserRepo struct {
	users  map[uint]*models.User
	nextID uint
}

func newStubUserRepo() *stubUserRepo {
	return &stubUserRepo{
		users:  make(map[uint]*models.User),
		nextID: 1,
	}
}

func (s *stubUserRepo) GetAll() ([]models.User, error) {
	var out []models.User
	for _, u := range s.users {
		out = append(out, *u)
	}
	return out, nil
}

func (s *stubUserRepo) GetByID(id uint) (*models.User, error) {
	u, ok := s.users[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *u
	return &cp, nil
}

func (s *stubUserRepo) GetByUsername(username string) (*models.User, error) {
	return s.GetByUsernameOrEmail(username)
}

func (s *stubUserRepo) GetByUsernameOrEmail(identifiers ...string) (*models.User, error) {
	for _, u := range s.users {
		for _, id := range identifiers {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				continue
			}
			if strings.EqualFold(u.Username, trimmed) || (u.Email != "" && strings.EqualFold(u.Email, trimmed)) {
				cp := *u
				return &cp, nil
			}
		}
	}
	return nil, errors.New("not found")
}

func (s *stubUserRepo) Create(u *models.User) error {
	if _, err := s.GetByUsernameOrEmail(u.Username); err == nil {
		return errors.New("Username sudah digunakan")
	}
	if u.AllowedMenus == "" {
		u.AllowedMenus = defaultAllowedMenusForRole(u.Role)
	}
	u.ID = s.nextID
	s.nextID++
	cp := *u
	s.users[cp.ID] = &cp
	return nil
}

func (s *stubUserRepo) Update(u *models.User, updatePassword bool) error {
	existing, ok := s.users[u.ID]
	if !ok {
		return errors.New("not found")
	}
	existing.FullName = u.FullName
	existing.Email = u.Email
	existing.Role = u.Role
	existing.AllowedMenus = u.AllowedMenus
	existing.IsActive = u.IsActive
	if u.AuthSource != "" {
		existing.AuthSource = u.AuthSource
	}
	return nil
}

func (s *stubUserRepo) ToggleActive(id uint) error {
	existing, ok := s.users[id]
	if !ok {
		return errors.New("not found")
	}
	existing.IsActive = !existing.IsActive
	return nil
}

func (s *stubUserRepo) Delete(id uint) error {
	delete(s.users, id)
	return nil
}

func (s *stubUserRepo) UpdateLastLogin(id uint) error {
	existing, ok := s.users[id]
	if !ok {
		return errors.New("not found")
	}
	now := time.Now()
	existing.LastLoginAt = &now
	return nil
}

func (s *stubUserRepo) VerifyPassword(user *models.User, password string) bool {
	if user == nil || strings.EqualFold(user.AuthSource, "ldap") {
		return false
	}
	return user.Password == password
}

func (s *stubUserRepo) SeedAdminUser() error { return nil }

type stubLDAPAuth struct {
	cfg config.LDAPConfig
	fn  func(username, password string) (*config.LDAPUserInfo, error)
}

func (s *stubLDAPAuth) Config() config.LDAPConfig { return s.cfg }
func (s *stubLDAPAuth) Authenticate(username, password string) (*config.LDAPUserInfo, error) {
	return s.fn(username, password)
}

func TestAuthRepo_LocalAdminFallback(t *testing.T) {
	t.Setenv("LDAP_ENABLED", "false")
	t.Setenv("LOGIN_API_URL", "")
	t.Setenv("PANEL_ADMIN_USER", "admin")
	t.Setenv("PANEL_ADMIN_PASS", "admin")

	repo := NewAuthRepository()

	// Case 1: Login sukses dengan kredensial default admin/admin
	resp, err := repo.CheckLoginViaAPI("admin", "admin")
	if err != nil {
		t.Fatalf("expected successful login with admin/admin, got error: %v", err)
	}
	if resp.Status != "success" || resp.Token == "" {
		t.Fatalf("expected status 'success' and valid token, got: %+v", resp)
	}

	// Case 2: Login gagal jika password salah
	_, err = repo.CheckLoginViaAPI("admin", "wrong_pass")
	if err == nil {
		t.Fatal("expected error for wrong password, got nil")
	}

	// Case 3: Login gagal jika username salah
	_, err = repo.CheckLoginViaAPI("wrong_user", "admin")
	if err == nil {
		t.Fatal("expected error for wrong username, got nil")
	}

	// Case 4: Backdoor "admin"/"admin123" ditolak bila PANEL_ADMIN_PASS diisi password khusus
	t.Setenv("PANEL_ADMIN_USER", "liveadmin")
	t.Setenv("PANEL_ADMIN_PASS", "S3cur3LiveP@ss!")
	for _, badPass := range []string{"admin", "admin123"} {
		if _, err := repo.CheckLoginViaAPI("liveadmin", badPass); err == nil {
			t.Fatalf("expected backdoor password %q to be rejected when PANEL_ADMIN_PASS is customized", badPass)
		}
	}
	customResp, err := repo.CheckLoginViaAPI("liveadmin", "S3cur3LiveP@ss!")
	if err != nil || customResp.Username != "liveadmin" {
		t.Fatalf("expected login with configured PANEL_ADMIN_PASS to succeed, got resp=%+v err=%v", customResp, err)
	}
}

func TestAuthRepo_LDAP_AutoProvisionGuestAndRoleUpdate(t *testing.T) {
	_ = os.Setenv("LOGIN_API_URL", "")
	userRepo := newStubUserRepo()
	ldapCfg := config.LDAPConfig{
		Enabled:         true,
		DefaultRole:     "guest",
		AdminAccounts:   []string{"pwijaya@ptbpi.co.id"},
		AllowLocalLogin: false,
	}

	ldapAuth := &stubLDAPAuth{
		cfg: ldapCfg,
		fn: func(username, password string) (*config.LDAPUserInfo, error) {
			if username == "staff@ptbpi.co.id" && password == "pass123" {
				return &config.LDAPUserInfo{
					AccountName: "staff",
					UPN:         "staff@ptbpi.co.id",
					Email:       "staff@ptbpi.co.id",
					FullName:    "Staff BPI",
				}, nil
			}
			if username == "pwijaya@ptbpi.co.id" && password == "adminpass" {
				return &config.LDAPUserInfo{
					AccountName: "pwijaya",
					UPN:         "pwijaya@ptbpi.co.id",
					Email:       "pwijaya@ptbpi.co.id",
					FullName:    "Pamungkas Wijaya",
				}, nil
			}
			return nil, config.ErrLDAPInvalidCredentials
		},
	}

	repo := NewAuthRepositoryWithLDAP(userRepo, ldapAuth)

	// 1. First-time login for regular LDAP user -> auto-created as role "guest"
	resp, err := repo.CheckLoginViaAPI("staff@ptbpi.co.id", "pass123")
	if err != nil {
		t.Fatalf("expected LDAP login success, got %v", err)
	}
	if resp.Role != "guest" || resp.AllowedMenus != "dashboard" || resp.Username != "staff" {
		t.Fatalf("unexpected guest login response: %+v", resp)
	}

	createdUser, err := userRepo.GetByUsernameOrEmail("staff@ptbpi.co.id")
	if err != nil {
		t.Fatalf("expected auto-provisioned user in DB, got %v", err)
	}
	if createdUser.Role != "guest" || createdUser.AuthSource != "ldap" || createdUser.Password == "pass123" {
		t.Fatalf("unexpected stored user: %+v", createdUser)
	}

	// 2. Admin changes staff's role in DB from guest -> operator
	createdUser.Role = "operator"
	createdUser.AllowedMenus = "dashboard,finance"
	_ = userRepo.Update(createdUser, false)

	// 3. Subsequent LDAP login preserves the updated role & menus
	resp2, err := repo.CheckLoginViaAPI("staff@ptbpi.co.id", "pass123")
	if err != nil {
		t.Fatalf("expected subsequent LDAP login success, got %v", err)
	}
	if resp2.Role != "operator" || resp2.AllowedMenus != "dashboard,finance" {
		t.Fatalf("expected preserved role operator & menus, got %+v", resp2)
	}

	// 4. First-time login for LDAP_ADMIN_ACCOUNTS -> auto-created as role "admin"
	adminResp, err := repo.CheckLoginViaAPI("pwijaya@ptbpi.co.id", "adminpass")
	if err != nil {
		t.Fatalf("expected LDAP admin login success, got %v", err)
	}
	if adminResp.Role != "admin" || adminResp.AllowedMenus != "*" {
		t.Fatalf("expected admin role, got %+v", adminResp)
	}

	// 5. Local admin fallback blocked when LDAP_ALLOW_LOCAL_LOGIN=false
	t.Setenv("PANEL_ADMIN_USER", "admin")
	t.Setenv("PANEL_ADMIN_PASS", "admin")
	if _, err := repo.CheckLoginViaAPI("admin", "admin"); err == nil {
		t.Fatal("expected local login to fail when LDAP_ALLOW_LOCAL_LOGIN=false")
	}

	// 6. Deactivated LDAP user rejected
	_ = userRepo.ToggleActive(createdUser.ID)
	if _, err := repo.CheckLoginViaAPI("staff@ptbpi.co.id", "pass123"); err == nil {
		t.Fatal("expected deactivated user to be rejected")
	}

	// 7. Existing local user in users table authenticates immediately even if LDAP is down
	_ = userRepo.Create(&models.User{
		Username:   "admin",
		Password:   "admin",
		FullName:   "System Administrator",
		Role:       "admin",
		AuthSource: "local",
		IsActive:   true,
	})
	downLDAP := &stubLDAPAuth{
		cfg: config.LDAPConfig{
			Enabled:         true,
			DefaultRole:     "guest",
			AllowLocalLogin: false,
		},
		fn: func(username, password string) (*config.LDAPUserInfo, error) {
			return nil, config.ErrLDAPUnavailable
		},
	}
	repoDown := NewAuthRepositoryWithLDAP(userRepo, downLDAP)
	fallbackResp, err := repoDown.CheckLoginViaAPI("admin", "admin")
	if err != nil {
		t.Fatalf("expected local user in users table to succeed even when LDAP is unavailable, got %v", err)
	}
	if fallbackResp.Role != "admin" || fallbackResp.Username != "admin" {
		t.Fatalf("unexpected fallback response: %+v", fallbackResp)
	}

	// 8. When user is not in users table and LDAP is unavailable, fallback to PANEL_ADMIN_USER works
	t.Setenv("PANEL_ADMIN_USER", "superadmin")
	t.Setenv("PANEL_ADMIN_PASS", "admin")
	envFallbackResp, err := repoDown.CheckLoginViaAPI("superadmin", "admin")
	if err != nil {
		t.Fatalf("expected fallback to local env admin when LDAP is unavailable, got %v", err)
	}
	if envFallbackResp.Role != "admin" || envFallbackResp.Username != "superadmin" {
		t.Fatalf("unexpected env fallback response: %+v", envFallbackResp)
	}
}
