package models

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"time"

	"gorm.io/gorm"
)

const (
	RoleAdmin    = "admin"
	RoleMerchant = "merchant"
	RolePartner  = "partner"
	RoleAgent    = "agent"

	KYCVerified = "verified"
	KYCPending  = "pending"
	KYCRejected = "rejected"
)

// User is the GORM model for the users table. Fields tagged `gorm:"-"` are
// computed for the API response and never stored.
type User struct {
	ID           int64     `gorm:"primaryKey" json:"id"`
	UUID         string    `gorm:"column:uuid;size:36;uniqueIndex" json:"uuid,omitempty"`
	PublicID     string    `gorm:"column:public_id;size:8;uniqueIndex" json:"public_id,omitempty"`
	Name         string    `gorm:"size:120;not null" json:"name"`
	Email        string    `gorm:"size:160;uniqueIndex;not null" json:"email"`
	PasswordHash string    `gorm:"column:password_hash;not null" json:"-"`
	Role         string    `gorm:"size:32;index;not null" json:"role"`
	PartnerID    *int64    `gorm:"column:partner_id;index" json:"partner_id,omitempty"`
	Balance               float64   `gorm:"type:numeric(14,2);not null;default:0" json:"balance"`
	SandboxBalance        float64   `gorm:"column:sandbox_balance;type:numeric(14,2);not null;default:0" json:"sandbox_balance"`
	Held                  float64   `gorm:"type:numeric(14,2);not null;default:0" json:"held"`
	CreditLimit           float64   `gorm:"column:credit_limit;type:numeric(14,2);not null;default:0" json:"credit_limit"`
	DepositChargePct      float64   `gorm:"column:deposit_charge_pct;type:numeric(6,2);not null;default:0" json:"deposit_charge_pct"`
	WithdrawChargePct     float64   `gorm:"column:withdraw_charge_pct;type:numeric(6,2);not null;default:0" json:"withdraw_charge_pct"`
	DepositCommissionPct  float64   `gorm:"column:deposit_commission_pct;type:numeric(6,2);not null;default:0" json:"deposit_commission_pct"`
	WithdrawCommissionPct float64   `gorm:"column:withdraw_commission_pct;type:numeric(6,2);not null;default:0" json:"withdraw_commission_pct"`
	IsActive              bool       `gorm:"column:is_active;not null;default:true" json:"is_active"`
	KYCStatus             string     `gorm:"column:kyc_status;size:24;not null;default:'verified';index" json:"kyc_status"`
	KYCPhone              string     `gorm:"column:kyc_phone;size:32;not null;default:''" json:"kyc_phone"`
	KYCNID                string     `gorm:"column:kyc_nid;size:64;not null;default:''" json:"kyc_nid"`
	KYCBusiness           string     `gorm:"column:kyc_business;size:160;not null;default:''" json:"kyc_business"`
	KYCPhoto              string     `gorm:"column:kyc_photo;type:text;not null;default:''" json:"kyc_photo"`
	KYCDocument           string     `gorm:"column:kyc_document;type:text;not null;default:''" json:"kyc_document"`
	KYCNote               string     `gorm:"column:kyc_note;size:255;not null;default:''" json:"kyc_note"`
	KYCSubmittedAt        *time.Time `gorm:"column:kyc_submitted_at" json:"kyc_submitted_at,omitempty"`
	KYCVerifiedAt         *time.Time `gorm:"column:kyc_verified_at" json:"kyc_verified_at,omitempty"`
	AvatarURL             string     `gorm:"column:avatar_url;type:text;not null;default:''" json:"avatar_url"`
	RedirectURL           string     `gorm:"column:redirect_url;type:text;not null;default:''" json:"redirect_url"`
	SuccessURL            string     `gorm:"column:success_url;type:text;not null;default:''" json:"success_url"`
	UpstreamMemberID      string     `gorm:"column:upstream_member_id;size:80;not null;default:''" json:"upstream_member_id,omitempty"`
	UpstreamUsername      string     `gorm:"column:upstream_username;size:80;not null;default:''" json:"upstream_username,omitempty"`
	UpstreamPublicKey     string     `gorm:"column:upstream_public_key;type:text;not null;default:''" json:"upstream_public_key,omitempty"`
	UpstreamAccessKey     string     `gorm:"column:upstream_access_key;type:text;not null;default:''" json:"-"`
	UpstreamSyncError     string     `gorm:"column:upstream_sync_error;type:text;not null;default:''" json:"upstream_sync_error,omitempty"`
	UpstreamResponse      string     `gorm:"column:upstream_response;type:text;not null;default:''" json:"-"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	TokenVersion          int64      `gorm:"not null;default:1" json:"-"`

	// Computed, not persisted.
	PartnerName   *string `gorm:"-" json:"partner_name,omitempty"`
	AgentCount    int     `gorm:"-" json:"agent_count"`
	TotalDeposit  float64 `gorm:"-" json:"total_deposit"`
	TotalWithdraw float64 `gorm:"-" json:"total_withdraw"`
}

func (User) TableName() string { return "users" }

// NewUUIDv4 generates a random RFC 4122 version 4 UUID.
func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// NewPublicID generates a unique random 8-digit numeric ID (10000000-99999999).
func NewPublicID(tx *gorm.DB) (string, error) {
	max := big.NewInt(90000000)
	for attempt := 0; attempt < 20; attempt++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		code := fmt.Sprintf("%08d", 10000000+n.Int64())
		if tx == nil {
			return code, nil
		}
		var cnt int64
		if err := tx.Model(&User{}).Where("public_id = ?", code).Count(&cnt).Error; err != nil {
			return "", err
		}
		if cnt == 0 {
			return code, nil
		}
	}
	return "", fmt.Errorf("failed to allocate unique 8-digit public_id")
}

// BeforeCreate ensures every new user receives a UUID and an 8-digit public_id.
func (u *User) BeforeCreate(tx *gorm.DB) error {
	if u.UUID == "" {
		id, err := NewUUIDv4()
		if err != nil {
			return err
		}
		u.UUID = id
	}
	if u.PublicID == "" {
		pid, err := NewPublicID(tx)
		if err != nil {
			return err
		}
		u.PublicID = pid
	}
	return nil
}

type PasswordResetToken struct {
	ID        int64      `gorm:"primaryKey"`
	UserID    int64      `gorm:"column:user_id;index;not null"`
	Email     string     `gorm:"size:160;index;not null"`
	Code      string     `gorm:"size:16;not null"`
	ExpiresAt time.Time  `gorm:"column:expires_at;not null"`
	UsedAt    *time.Time `gorm:"column:used_at"`
	Attempts  int        `gorm:"column:attempts;not null;default:0"`
	CreatedAt time.Time  `json:"created_at"`
}

// MaxPasswordResetAttempts is how many wrong codes a reset token survives.
const MaxPasswordResetAttempts = 5

func (PasswordResetToken) TableName() string { return "password_reset_tokens" }

func IsValidRole(role string) bool {
	switch role {
	case RoleAdmin, RoleMerchant, RolePartner, RoleAgent:
		return true
	default:
		return false
	}
}

// enrichUsers fills PartnerName and AgentCount for a set of users using GORM
// aggregate queries (no raw row scanning).
func enrichUsers(ctx context.Context, db *gorm.DB, users []User) error {
	if len(users) == 0 {
		return nil
	}

	// Agent counts grouped by partner_id.
	type countRow struct {
		PartnerID int64
		C         int
	}
	// Only partners in this list can have agents, so count just for them. The
	// old query grouped the entire users table on every call — and FindUserByID
	// runs on every authenticated request.
	partnerIDs := make([]int64, 0)
	for _, u := range users {
		if u.Role == RolePartner {
			partnerIDs = append(partnerIDs, u.ID)
		}
	}
	var counts []countRow
	if len(partnerIDs) > 0 {
		if err := db.WithContext(ctx).Model(&User{}).
			Select("partner_id, COUNT(*) AS c").
			Where("partner_id IN ?", partnerIDs).
			Group("partner_id").
			Scan(&counts).Error; err != nil {
			return err
		}
	}
	countByPartner := make(map[int64]int, len(counts))
	for _, c := range counts {
		countByPartner[c.PartnerID] = c.C
	}

	// Names for every referenced partner.
	ids := make([]int64, 0)
	seen := map[int64]bool{}
	for _, u := range users {
		if u.PartnerID != nil && !seen[*u.PartnerID] {
			seen[*u.PartnerID] = true
			ids = append(ids, *u.PartnerID)
		}
	}
	nameByID := make(map[int64]string)
	if len(ids) > 0 {
		type nameRow struct {
			ID   int64
			Name string
		}
		var names []nameRow
		if err := db.WithContext(ctx).Model(&User{}).
			Select("id, name").Where("id IN ?", ids).Scan(&names).Error; err != nil {
			return err
		}
		for _, n := range names {
			nameByID[n.ID] = n.Name
		}
	}

	for i := range users {
		users[i].AgentCount = countByPartner[users[i].ID]
		if users[i].PartnerID != nil {
			if n, ok := nameByID[*users[i].PartnerID]; ok {
				name := n
				users[i].PartnerName = &name
			}
		}
	}
	return nil
}

func enrichUser(ctx context.Context, db *gorm.DB, u *User) error {
	tmp := []User{*u}
	if err := enrichUsers(ctx, db, tmp); err != nil {
		return err
	}
	*u = tmp[0]
	return nil
}

// FindUserByEmail returns the user with the given email, or nil if none.
func FindUserByEmail(ctx context.Context, db *gorm.DB, email string) (*User, error) {
	var u User
	err := db.WithContext(ctx).Where("email = ?", email).First(&u).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	if err := enrichUser(ctx, db, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// FindUserByID returns the user with the given id, or nil if none.
func FindUserByID(ctx context.Context, db *gorm.DB, id int64) (*User, error) {
	var u User
	err := db.WithContext(ctx).First(&u, id).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	if err := enrichUser(ctx, db, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// ListUsers returns users filtered by role (including "staff" or "gateway")
// and/or partner, ordered by id.
func ListUsers(ctx context.Context, db *gorm.DB, roleFilter string, partnerID *int64) ([]User, error) {
	q := db.WithContext(ctx).Model(&User{}).Order("id ASC")
	switch roleFilter {
	case "":
	case "staff":
		q = q.Where("role NOT IN ?", []string{RoleMerchant, RolePartner, RoleAgent})
	case "gateway":
		q = q.Where("role IN ?", []string{RoleMerchant, RolePartner, RoleAgent})
	default:
		q = q.Where("role = ?", roleFilter)
	}
	if partnerID != nil {
		q = q.Where("partner_id = ?", *partnerID)
	}
	users := []User{}
	if err := q.Find(&users).Error; err != nil {
		return nil, err
	}
	if err := enrichUsers(ctx, db, users); err != nil {
		return nil, err
	}
	if err := enrichUserLedgerStats(ctx, db, users); err != nil {
		return nil, err
	}
	return users, nil
}

// enrichUserLedgerStats aggregates completed deposit and withdraw totals per user
// using the composite idx_bt_user_stats (user_id, status, kind) index.
func enrichUserLedgerStats(ctx context.Context, db *gorm.DB, users []User) error {
	if len(users) == 0 {
		return nil
	}
	userIDs := make([]int64, 0, len(users))
	for _, u := range users {
		userIDs = append(userIDs, u.ID)
	}
	type statRow struct {
		UserID int64
		Kind   string
		Total  float64
	}
	var rows []statRow
	if err := db.WithContext(ctx).
		Table("balance_transactions").
		Select("user_id, kind, COALESCE(SUM(amount), 0) AS total").
		Where("user_id IN ? AND status = ? AND kind IN ?", userIDs, StatusCompleted, []string{"deposit", "withdraw"}).
		Group("user_id, kind").
		Scan(&rows).Error; err != nil {
		return err
	}
	dep := make(map[int64]float64, len(users))
	wd := make(map[int64]float64, len(users))
	for _, r := range rows {
		if r.Kind == "deposit" {
			dep[r.UserID] = r.Total
		} else if r.Kind == "withdraw" {
			wd[r.UserID] = r.Total
		}
	}
	for i := range users {
		users[i].TotalDeposit = dep[users[i].ID]
		users[i].TotalWithdraw = wd[users[i].ID]
	}
	return nil
}

// CreateUserOptions holds optional profile, limit, and rate overrides when an admin creates an account.
type CreateUserOptions struct {
	KYCBusiness       string
	KYCPhone          string
	KYCNID            string
	KYCStatus         string
	RedirectURL       string
	CreditLimit       *float64
	IsActive          *bool
	DepositChargePct  *float64
	WithdrawChargePct *float64
}

// CreateUser inserts a new user, inheriting default charge/commission rates (flat and per-MFS/type) from their role.
func CreateUser(ctx context.Context, db *gorm.DB, name, email, passwordHash, role string, partnerID *int64) (*User, error) {
	return CreateUserWithOptions(ctx, db, name, email, passwordHash, role, partnerID, CreateUserOptions{})
}

// CreateUserWithOptions inserts a new user with optional profile, credit limit, status, and charge overrides.
func CreateUserWithOptions(ctx context.Context, db *gorm.DB, name, email, passwordHash, role string, partnerID *int64, opts CreateUserOptions) (*User, error) {
	isActive := true
	if opts.IsActive != nil {
		isActive = *opts.IsActive
	}
	kycStatus := KYCVerified
	if opts.KYCStatus != "" {
		kycStatus = opts.KYCStatus
	}
	var kycVerifiedAt *time.Time
	if kycStatus == KYCVerified {
		now := time.Now()
		kycVerifiedAt = &now
	}
	u := User{
		Name:          name,
		Email:         email,
		PasswordHash:  passwordHash,
		Role:          role,
		PartnerID:     partnerID,
		IsActive:      isActive,
		KYCStatus:     kycStatus,
		KYCVerifiedAt: kycVerifiedAt,
		KYCBusiness:   opts.KYCBusiness,
		KYCPhone:      opts.KYCPhone,
		KYCNID:        opts.KYCNID,
		RedirectURL:   opts.RedirectURL,
	}
	if opts.CreditLimit != nil {
		u.CreditLimit = *opts.CreditLimit
	}
	return createUserWithKYCAndOverrides(ctx, db, u, opts.DepositChargePct, opts.WithdrawChargePct)
}

// CreateSelfRegisteredUser inserts a public self-registered user with pending KYC status.
func CreateSelfRegisteredUser(ctx context.Context, db *gorm.DB, u User) (*User, error) {
	now := time.Now()
	u.IsActive = true
	u.KYCStatus = KYCPending
	u.KYCSubmittedAt = &now
	return createUserWithKYC(ctx, db, u)
}

func createUserWithKYC(ctx context.Context, db *gorm.DB, u User) (*User, error) {
	return createUserWithKYCAndOverrides(ctx, db, u, nil, nil)
}

func createUserWithKYCAndOverrides(ctx context.Context, db *gorm.DB, u User, overrideDepositCharge, overrideWithdrawCharge *float64) (*User, error) {
	rc, err := GetRoleCharge(ctx, db, u.Role)
	if err != nil {
		return nil, err
	}
	roleMFS, err := ListRoleMFSCharges(ctx, db, u.Role)
	if err != nil {
		return nil, err
	}
	u.DepositChargePct = rc.DepositChargePct
	u.WithdrawChargePct = rc.WithdrawChargePct
	if overrideDepositCharge != nil {
		u.DepositChargePct = *overrideDepositCharge
	}
	if overrideWithdrawCharge != nil {
		u.WithdrawChargePct = *overrideWithdrawCharge
	}
	u.DepositCommissionPct = rc.DepositCommissionPct
	u.WithdrawCommissionPct = rc.WithdrawCommissionPct
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&u).Error; err != nil {
			return err
		}
		if len(roleMFS) > 0 {
			rows := make([]UserMFSCharge, 0, len(roleMFS))
			for _, r := range roleMFS {
				rows = append(rows, UserMFSCharge{
					UserID:                u.ID,
					Provider:              r.Provider,
					MFSType:               r.MFSType,
					DepositChargePct:      r.DepositChargePct,
					WithdrawChargePct:     r.WithdrawChargePct,
					DepositCommissionPct:  r.DepositCommissionPct,
					WithdrawCommissionPct: r.WithdrawCommissionPct,
				})
			}
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return FindUserByID(ctx, db, u.ID)
}

// ListActiveVerifiedPartners returns active, KYC-verified partners for public registration dropdowns.
func ListActiveVerifiedPartners(ctx context.Context, db *gorm.DB) ([]User, error) {
	var rows []User
	err := db.WithContext(ctx).
		Select("id, name").
		Where("role = ? AND is_active = ? AND kyc_status = ?", RolePartner, true, KYCVerified).
		Order("name ASC").
		Find(&rows).Error
	return rows, err
}

// UpdateUserFields applies a partial update (name, role, partner_id, is_active)
// and returns the refreshed user, or nil if the id does not exist.
func UpdateUserFields(ctx context.Context, db *gorm.DB, id int64, fields map[string]any) (*User, error) {
	if len(fields) == 0 {
		return FindUserByID(ctx, db, id)
	}
	res := db.WithContext(ctx).Model(&User{}).Where("id = ?", id).Updates(fields)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return FindUserByID(ctx, db, id)
}

// UpdateUserStatus flips is_active and returns the updated user, or nil if none.
func UpdateUserStatus(ctx context.Context, db *gorm.DB, id int64, isActive bool) (*User, error) {
	res := db.WithContext(ctx).Model(&User{}).Where("id = ?", id).Update("is_active", isActive)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return FindUserByID(ctx, db, id)
}

// DeleteUserPermanently removes a user and all user-owned records in a transaction.
func DeleteUserPermanently(ctx context.Context, db *gorm.DB, id int64) (bool, error) {
	var deleted bool
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Detach any agents assigned to this partner.
		if err := tx.Model(&User{}).Where("partner_id = ?", id).Update("partner_id", nil).Error; err != nil {
			return err
		}
		// Clear counterparty references on other users' ledger entries before removing user's own rows.
		if err := tx.Model(&BalanceTransaction{}).Where("counterparty_id = ?", id).Update("counterparty_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&BalanceTransaction{}).Error; err != nil {
			return err
		}
		if err := tx.Where("merchant_id = ?", id).Delete(&PaymentSession{}).Error; err != nil {
			return err
		}
		if err := tx.Where("merchant_id = ?", id).Delete(&SandboxPaymentSession{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&UserMFSCharge{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&MFSAccount{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&DeveloperConfig{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&PasswordResetToken{}).Error; err != nil {
			return err
		}
		res := tx.Where("id = ?", id).Delete(&User{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected > 0
		return nil
	})
	return deleted, err
}
