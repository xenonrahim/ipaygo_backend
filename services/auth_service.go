package services

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"backend/config"
	"backend/models"
	"backend/utils"

	"gorm.io/gorm"
)

type AuthService struct {
	Cfg *config.Config
	DB  *gorm.DB
}

type AuthSession struct {
	Token       string       `json:"token"`
	User        *models.User `json:"user"`
	Permissions []string     `json:"permissions"`
}

type RegisterInput struct {
	Name        string
	Email       string
	Password    string
	Role        string
	PartnerID   *int64
	KYCPhone    string
	KYCNID      string
	KYCBusiness string
	KYCPhoto    string
	KYCDocument string
}

func (s *AuthService) Register(ctx context.Context, input RegisterInput) (*AuthSession, error) {
	role := strings.ToLower(strings.TrimSpace(input.Role))
	if role != models.RoleMerchant && role != models.RolePartner && role != models.RoleAgent {
		return nil, NewError(http.StatusBadRequest, "role must be merchant, partner, or agent")
	}
	if strings.TrimSpace(input.KYCPhone) == "" {
		return nil, NewError(http.StatusBadRequest, "phone number is required for KYC")
	}

	var partnerID *int64
	if role == models.RoleAgent && input.PartnerID != nil {
		p, err := models.FindUserByID(ctx, s.DB, *input.PartnerID)
		if err != nil {
			return nil, WrapError(http.StatusInternalServerError, "failed to validate partner", err)
		}
		if p == nil || p.Role != models.RolePartner || !p.IsActive || p.KYCStatus != models.KYCVerified {
			return nil, NewError(http.StatusBadRequest, "selected partner is not valid")
		}
		partnerID = input.PartnerID
	}

	hash, err := utils.HashPassword(input.Password)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to hash password", err)
	}

	u, err := models.CreateSelfRegisteredUser(ctx, s.DB, models.User{
		Name:         strings.TrimSpace(input.Name),
		Email:        strings.ToLower(strings.TrimSpace(input.Email)),
		PasswordHash: hash,
		Role:         role,
		PartnerID:    partnerID,
		KYCPhone:     strings.TrimSpace(input.KYCPhone),
		KYCNID:       strings.TrimSpace(input.KYCNID),
		KYCBusiness:  strings.TrimSpace(input.KYCBusiness),
		KYCPhoto:     strings.TrimSpace(input.KYCPhoto),
		KYCDocument:  strings.TrimSpace(input.KYCDocument),
	})
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return nil, NewError(http.StatusConflict, "email already exists")
		}
		return nil, WrapError(http.StatusInternalServerError, "failed to create account", err)
	}

	return s.buildSession(ctx, u)
}

func (s *AuthService) SubmitKYC(ctx context.Context, actor *models.User, phone, nid, business, photo, document string) (*models.User, error) {
	if actor == nil {
		return nil, NewError(http.StatusUnauthorized, "unauthorized")
	}
	if strings.TrimSpace(phone) == "" {
		return nil, NewError(http.StatusBadRequest, "phone number is required")
	}
	now := time.Now()
	fields := map[string]any{
		"kyc_phone":        strings.TrimSpace(phone),
		"kyc_nid":          strings.TrimSpace(nid),
		"kyc_business":     strings.TrimSpace(business),
		"kyc_photo":        strings.TrimSpace(photo),
		"kyc_document":     strings.TrimSpace(document),
		"kyc_status":       models.KYCPending,
		"kyc_note":         "",
		"kyc_submitted_at": &now,
	}
	u, err := models.UpdateUserFields(ctx, s.DB, actor.ID, fields)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update KYC", err)
	}
	return u, nil
}

func (s *AuthService) PublicPartners(ctx context.Context) ([]models.User, error) {
	return models.ListActiveVerifiedPartners(ctx, s.DB)
}

func (s *AuthService) Login(ctx context.Context, email, password string) (*AuthSession, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" || password == "" {
		return nil, NewError(http.StatusBadRequest, "email and password are required")
	}
	user, err := models.FindUserByEmail(ctx, s.DB, cleanEmail)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if user == nil || !utils.CheckPassword(user.PasswordHash, password) {
		return nil, NewError(http.StatusUnauthorized, "invalid email or password")
	}
	if !user.IsActive {
		return nil, NewError(http.StatusForbidden, "account is inactive")
	}

	return s.buildSession(ctx, user)
}

func (s *AuthService) Impersonate(ctx context.Context, actor *models.User, targetID int64) (*AuthSession, error) {
	if actor == nil || actor.Role != models.RoleAdmin {
		return nil, NewError(http.StatusForbidden, "only admins can sign in as another user")
	}

	target, err := models.FindUserByID(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "database error", err)
	}
	if target == nil {
		return nil, NewError(http.StatusNotFound, "user not found")
	}
	if !target.IsActive {
		return nil, NewError(http.StatusForbidden, "account is inactive")
	}

	return s.buildSession(ctx, target)
}

func (s *AuthService) RefreshSession(ctx context.Context, actor *models.User) (*AuthSession, error) {
	if actor == nil {
		return nil, NewError(http.StatusUnauthorized, "unauthorized")
	}
	if !actor.IsActive {
		return nil, NewError(http.StatusForbidden, "account is inactive")
	}
	return s.buildSession(ctx, actor)
}

func (s *AuthService) UpdateProfile(ctx context.Context, actor *models.User, name, avatarURL, redirectURL, successURL *string) (*models.User, error) {
	if actor == nil {
		return nil, NewError(http.StatusUnauthorized, "unauthorized")
	}
	fields := map[string]any{}
	if name != nil {
		trimmed := strings.TrimSpace(*name)
		if len(trimmed) < 2 {
			return nil, NewError(http.StatusBadRequest, "name must be at least 2 characters")
		}
		fields["name"] = trimmed
	}
	if avatarURL != nil {
		fields["avatar_url"] = strings.TrimSpace(*avatarURL)
	}
	if redirectURL != nil {
		fields["redirect_url"] = strings.TrimSpace(*redirectURL)
	}
	if successURL != nil {
		fields["success_url"] = strings.TrimSpace(*successURL)
	}
	if len(fields) == 0 {
		return actor, nil
	}
	u, err := models.UpdateUserFields(ctx, s.DB, actor.ID, fields)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update profile", err)
	}
	return u, nil
}

func (s *AuthService) ChangePassword(ctx context.Context, actor *models.User, currentPassword, newPassword string) (string, error) {
	if actor == nil {
		return "", NewError(http.StatusUnauthorized, "unauthorized")
	}
	if len(newPassword) < 6 {
		return "", NewError(http.StatusBadRequest, "new password must be at least 6 characters")
	}
	if !utils.CheckPassword(actor.PasswordHash, currentPassword) {
		return "", NewError(http.StatusBadRequest, "current password is incorrect")
	}
	hash, err := utils.HashPassword(newPassword)
	if err != nil {
		return "", WrapError(http.StatusInternalServerError, "failed to hash password", err)
	}
	updated, err := models.UpdateUserFields(ctx, s.DB, actor.ID, map[string]any{
		"password_hash": hash,
		"token_version": gorm.Expr("token_version + 1"),
	})
	if err != nil {
		return "", WrapError(http.StatusInternalServerError, "failed to update password", err)
	}
	token, err := utils.GenerateToken(s.Cfg.JWTSecret, updated.ID, updated.Email, updated.Role, updated.TokenVersion)
	if err != nil {
		return "", WrapError(http.StatusInternalServerError, "failed to generate token", err)
	}
	return token, nil
}

func (s *AuthService) ForgotPassword(ctx context.Context, email string) (string, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" {
		return "", NewError(http.StatusBadRequest, "email is required")
	}
	user, err := models.FindUserByEmail(ctx, s.DB, cleanEmail)
	if err != nil {
		return "", WrapError(http.StatusInternalServerError, "database error", err)
	}
	if user == nil {
		return "", NewError(http.StatusNotFound, "no account found with that email")
	}
	if !user.IsActive {
		return "", NewError(http.StatusForbidden, "account is inactive")
	}

	// At most 3 codes per email per 15 minutes; each code allows only a few
	// guesses, so this caps how many guesses an attacker can ever get.
	var recent int64
	if err := s.DB.WithContext(ctx).Model(&models.PasswordResetToken{}).
		Where("email = ? AND created_at > ?", cleanEmail, time.Now().Add(-15*time.Minute)).
		Count(&recent).Error; err == nil && recent >= 3 {
		return "", NewError(http.StatusTooManyRequests, "too many reset requests — please wait 15 minutes and try again")
	}

	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", WrapError(http.StatusInternalServerError, "failed to generate reset code", err)
	}
	code := fmt.Sprintf("%06d", n.Int64())
	tok := models.PasswordResetToken{
		UserID:    user.ID,
		Email:     cleanEmail,
		Code:      code,
		ExpiresAt: time.Now().Add(15 * time.Minute),
	}
	if err := s.DB.WithContext(ctx).Create(&tok).Error; err != nil {
		return "", WrapError(http.StatusInternalServerError, "failed to store reset code", err)
	}
	return code, nil
}

func (s *AuthService) ResetPassword(ctx context.Context, email, code, newPassword string) error {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	cleanCode := strings.TrimSpace(code)
	if cleanEmail == "" || cleanCode == "" {
		return NewError(http.StatusBadRequest, "email and reset code are required")
	}
	if len(newPassword) < 6 {
		return NewError(http.StatusBadRequest, "new password must be at least 6 characters")
	}

	// Only the newest live code for this email counts, and it dies after
	// MaxPasswordResetAttempts wrong guesses, so a 6-digit code cannot be brute-forced.
	var tok models.PasswordResetToken
	err := s.DB.WithContext(ctx).
		Where("email = ? AND used_at IS NULL AND expires_at > ?", cleanEmail, time.Now()).
		Order("id DESC").
		First(&tok).Error
	if err != nil {
		return NewError(http.StatusBadRequest, "invalid or expired reset code")
	}
	if subtle.ConstantTimeCompare([]byte(tok.Code), []byte(cleanCode)) != 1 {
		// Increment in SQL, then expire the code once the limit is reached, so
		// parallel guesses cannot all read the same old attempt count.
		db := s.DB.WithContext(ctx).Model(&models.PasswordResetToken{})
		db.Where("id = ?", tok.ID).Update("attempts", gorm.Expr("attempts + 1"))
		res := s.DB.WithContext(ctx).Model(&models.PasswordResetToken{}).
			Where("id = ? AND attempts >= ? AND used_at IS NULL", tok.ID, models.MaxPasswordResetAttempts).
			Update("used_at", time.Now())
		if res.RowsAffected > 0 || tok.Attempts+1 >= models.MaxPasswordResetAttempts {
			return NewError(http.StatusBadRequest, "too many wrong codes — request a new reset code")
		}
		return NewError(http.StatusBadRequest, "invalid or expired reset code")
	}

	hash, err := utils.HashPassword(newPassword)
	if err != nil {
		return WrapError(http.StatusInternalServerError, "failed to hash password", err)
	}
	if _, err := models.UpdateUserFields(ctx, s.DB, tok.UserID, map[string]any{
		"password_hash": hash,
		"token_version": gorm.Expr("token_version + 1"),
	}); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to update password", err)
	}

	now := time.Now()
	s.DB.WithContext(ctx).
		Model(&models.PasswordResetToken{}).
		Where("user_id = ? AND used_at IS NULL", tok.UserID).
		Update("used_at", &now)
	return nil
}

func (s *AuthService) buildSession(ctx context.Context, user *models.User) (*AuthSession, error) {
	perms, err := models.GetRolePermissions(ctx, s.DB, user.Role)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load permissions", err)
	}

	token, err := utils.GenerateToken(s.Cfg.JWTSecret, user.ID, user.Email, user.Role, user.TokenVersion)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to generate token", err)
	}

	return &AuthSession{
		Token:       token,
		User:        user,
		Permissions: perms,
	}, nil
}
