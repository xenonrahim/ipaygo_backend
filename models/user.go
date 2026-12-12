package models

import (
	"context"
	"time"

	"gorm.io/gorm"
)

const (
	RoleAdmin    = "admin"
	RoleMerchant = "merchant"
	RolePartner  = "partner"
	RoleAgent    = "agent"
)

// User is the GORM model for the users table. Fields tagged `gorm:"-"` are
// computed for the API response and never stored.
type User struct {
	ID           int64     `gorm:"primaryKey" json:"id"`
	Name         string    `gorm:"size:120;not null" json:"name"`
	Email        string    `gorm:"size:160;uniqueIndex;not null" json:"email"`
	PasswordHash string    `gorm:"column:password_hash;not null" json:"-"`
	Role         string    `gorm:"size:32;index;not null" json:"role"`
	PartnerID    *int64    `gorm:"column:partner_id;index" json:"partner_id,omitempty"`
	Balance               float64   `gorm:"type:numeric(14,2);not null;default:0" json:"balance"`
	Held                  float64   `gorm:"type:numeric(14,2);not null;default:0" json:"held"`
	CreditLimit           float64   `gorm:"column:credit_limit;type:numeric(14,2);not null;default:0" json:"credit_limit"`
	DepositChargePct      float64   `gorm:"column:deposit_charge_pct;type:numeric(6,2);not null;default:0" json:"deposit_charge_pct"`
	WithdrawChargePct     float64   `gorm:"column:withdraw_charge_pct;type:numeric(6,2);not null;default:0" json:"withdraw_charge_pct"`
	DepositCommissionPct  float64   `gorm:"column:deposit_commission_pct;type:numeric(6,2);not null;default:0" json:"deposit_commission_pct"`
	WithdrawCommissionPct float64   `gorm:"column:withdraw_commission_pct;type:numeric(6,2);not null;default:0" json:"withdraw_commission_pct"`
	IsActive              bool      `gorm:"column:is_active;not null;default:true" json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`

	// Computed, not persisted.
	PartnerName *string `gorm:"-" json:"partner_name,omitempty"`
	AgentCount  int     `gorm:"-" json:"agent_count"`
}

func (User) TableName() string { return "users" }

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
	var counts []countRow
	if err := db.WithContext(ctx).Model(&User{}).
		Select("partner_id, COUNT(*) AS c").
		Where("partner_id IS NOT NULL").
		Group("partner_id").
		Scan(&counts).Error; err != nil {
		return err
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
	return users, nil
}

// CreateUser inserts a new user, inheriting default charge/commission rates (flat and per-MFS/type) from their role.
func CreateUser(ctx context.Context, db *gorm.DB, name, email, passwordHash, role string, partnerID *int64) (*User, error) {
	rc, err := GetRoleCharge(ctx, db, role)
	if err != nil {
		return nil, err
	}
	roleMFS, err := ListRoleMFSCharges(ctx, db, role)
	if err != nil {
		return nil, err
	}
	u := User{
		Name:                  name,
		Email:                 email,
		PasswordHash:          passwordHash,
		Role:                  role,
		PartnerID:             partnerID,
		DepositChargePct:      rc.DepositChargePct,
		WithdrawChargePct:     rc.WithdrawChargePct,
		DepositCommissionPct:  rc.DepositCommissionPct,
		WithdrawCommissionPct: rc.WithdrawCommissionPct,
	}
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
