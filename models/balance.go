package models

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Transaction kinds and statuses.
const (
	TxnDeposit    = "deposit"
	TxnWithdrawal = "withdrawal"
	TxnAdjustment = "adjustment"
	TxnReversal   = "reversal"

	StatusPending   = "pending"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusReversed  = "reversed"
)

var (
	ErrOverCreditLimit = errors.New("amount exceeds available balance and credit limit")
	ErrNotPending      = errors.New("transaction is not pending")
	ErrNotReversible   = errors.New("transaction cannot be reversed")
	ErrTxnNotFound     = errors.New("transaction not found")
)

// BalanceTransaction is the GORM model for the balance_transactions table.
type BalanceTransaction struct {
	ID             int64      `gorm:"primaryKey"`
	Reference      string     `gorm:"size:32;index"`
	UserID         int64      `gorm:"column:user_id;index;not null"`
	Kind           string     `gorm:"size:16;not null;default:'adjustment'"`
	Type           string     `gorm:"size:16;not null"`
	Status         string     `gorm:"size:16;index;not null;default:'completed'"`
	Method         string     `gorm:"size:24;not null;default:'manual'"`
	Amount         float64    `gorm:"type:numeric(14,2);not null"`
	BalanceBefore  float64    `gorm:"column:balance_before;type:numeric(14,2);not null;default:0"`
	BalanceAfter   float64    `gorm:"column:balance_after;type:numeric(14,2);not null;default:0"`
	HeldAfter      float64    `gorm:"column:held_after;type:numeric(14,2);not null;default:0"`
	Note           string     `gorm:"not null;default:''"`
	ReversalOf     *int64     `gorm:"column:reversal_of"`
	RequestedBy    *int64     `gorm:"column:requested_by"`
	CreatedBy      *int64     `gorm:"column:created_by"`
	ReviewedBy     *int64     `gorm:"column:reviewed_by"`
	ReviewedAt     *time.Time `gorm:"column:reviewed_at"`
	IdempotencyKey *string    `gorm:"column:idempotency_key;index"`
	CounterpartyID *int64     `gorm:"column:counterparty_id"`
	MFSAccountID     *int64     `gorm:"column:mfs_account_id"`
	MFSNumber        string     `gorm:"column:mfs_number;size:24;not null;default:''"`
	MFSProvider      string     `gorm:"column:mfs_provider;size:16;not null;default:''"`
	MFSType          string     `gorm:"column:mfs_type;size:16;not null;default:''"`
	ChargeAmount     float64    `gorm:"column:charge_amount;type:numeric(14,2);not null;default:0"`
	CommissionAmount float64    `gorm:"column:commission_amount;type:numeric(14,2);not null;default:0"`
	AdminProfit      float64    `gorm:"column:admin_profit;type:numeric(14,2);not null;default:0"`
	MirrorOf         *int64     `gorm:"column:mirror_of"`
	CreatedAt        time.Time
}

func (BalanceTransaction) TableName() string { return "balance_transactions" }

// TransactionView is the enriched API shape (with joined account/actor names).
type TransactionView struct {
	ID               int64      `gorm:"column:id" json:"id"`
	Reference        string     `gorm:"column:reference" json:"reference"`
	UserID           int64      `gorm:"column:user_id" json:"user_id"`
	UserName         string     `gorm:"column:user_name" json:"user_name"`
	UserRole         string     `gorm:"column:user_role" json:"user_role"`
	Kind             string     `gorm:"column:kind" json:"kind"`
	Type             string     `gorm:"column:type" json:"type"`
	Status           string     `gorm:"column:status" json:"status"`
	Method           string     `gorm:"column:method" json:"method"`
	Amount           float64    `gorm:"column:amount" json:"amount"`
	BalanceBefore    float64    `gorm:"column:balance_before" json:"balance_before"`
	BalanceAfter     float64    `gorm:"column:balance_after" json:"balance_after"`
	HeldAfter        float64    `gorm:"column:held_after" json:"held_after"`
	Note             string     `gorm:"column:note" json:"note"`
	ReversalOf       *int64     `gorm:"column:reversal_of" json:"reversal_of,omitempty"`
	RequestedBy      *int64     `gorm:"column:requested_by" json:"requested_by,omitempty"`
	RequestedName    *string    `gorm:"column:requested_by_name" json:"requested_by_name,omitempty"`
	CreatedBy        *int64     `gorm:"column:created_by" json:"created_by,omitempty"`
	CreatedByName    *string    `gorm:"column:created_by_name" json:"created_by_name,omitempty"`
	ReviewedBy       *int64     `gorm:"column:reviewed_by" json:"reviewed_by,omitempty"`
	ReviewedName     *string    `gorm:"column:reviewed_by_name" json:"reviewed_by_name,omitempty"`
	ReviewedAt       *time.Time `gorm:"column:reviewed_at" json:"reviewed_at,omitempty"`
	CounterpartyID   *int64     `gorm:"column:counterparty_id" json:"counterparty_id,omitempty"`
	CounterpartyName *string    `gorm:"column:counterparty_name" json:"counterparty_name,omitempty"`
	CounterpartyRole *string    `gorm:"column:counterparty_role" json:"counterparty_role,omitempty"`
	MFSNumber        string     `gorm:"column:mfs_number" json:"mfs_number,omitempty"`
	MFSProvider      string     `gorm:"column:mfs_provider" json:"mfs_provider,omitempty"`
	MFSType          string     `gorm:"column:mfs_type" json:"mfs_type,omitempty"`
	ChargeAmount     float64    `gorm:"column:charge_amount" json:"charge_amount"`
	CommissionAmount float64    `gorm:"column:commission_amount" json:"commission_amount"`
	AdminProfit      float64    `gorm:"column:admin_profit" json:"admin_profit"`
	MirrorOf         *int64     `gorm:"column:mirror_of" json:"mirror_of,omitempty"`
	CreatedAt        time.Time  `gorm:"column:created_at" json:"created_at"`
}

const viewSelect = `
	t.id, t.reference, t.user_id, u.name AS user_name, u.role AS user_role,
	t.kind, t.type, t.status, t.method,
	t.amount::float8 AS amount, t.balance_before::float8 AS balance_before, t.balance_after::float8 AS balance_after, t.held_after::float8 AS held_after,
	t.note, t.reversal_of,
	t.requested_by, rq.name AS requested_by_name,
	t.created_by, cb.name AS created_by_name,
	t.reviewed_by, rv.name AS reviewed_by_name,
	t.reviewed_at,
	t.counterparty_id, cp.name AS counterparty_name, cp.role AS counterparty_role,
	t.mfs_number, t.mfs_provider, t.mfs_type,
	t.charge_amount::float8 AS charge_amount, t.commission_amount::float8 AS commission_amount, t.admin_profit::float8 AS admin_profit,
	t.mirror_of,
	t.created_at`

func viewQuery(ctx context.Context, db *gorm.DB) *gorm.DB {
	return db.WithContext(ctx).
		Table("balance_transactions AS t").
		Joins("JOIN users u ON u.id = t.user_id").
		Joins("LEFT JOIN users rq ON rq.id = t.requested_by").
		Joins("LEFT JOIN users cb ON cb.id = t.created_by").
		Joins("LEFT JOIN users rv ON rv.id = t.reviewed_by").
		Joins("LEFT JOIN users cp ON cp.id = t.counterparty_id").
		Select(viewSelect)
}

// lockUser locks a user row inside a transaction and returns current balances.
func lockUser(tx *gorm.DB, userID int64) (balance, held, creditLimit float64, found bool, err error) {
	var u User
	e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, userID).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return 0, 0, 0, false, nil
	}
	if e != nil {
		return 0, 0, 0, false, e
	}
	return u.Balance, u.Held, u.CreditLimit, true, nil
}

// createTxn inserts a ledger row and stamps its reference (within tx).
func createTxn(tx *gorm.DB, bt *BalanceTransaction) error {
	if err := tx.Create(bt).Error; err != nil {
		return err
	}
	bt.Reference = fmt.Sprintf("TXN-%06d", bt.ID)
	return tx.Model(bt).Update("reference", bt.Reference).Error
}

func ptr[T any](v T) *T { return &v }

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// postMirrors applies the opposite settlement to the counterparty cash point
// (agent or partner) and, when the counterparty is an agent, to its partner —
// the "partner also mirrors" rule. Each move records its own ledger entry.
func postMirrors(tx *gorm.DB, counterpartyID int64, delta float64, kind string, mirrorOf, merchantUserID, actorID int64, mfsNumber, mfsProvider, mfsType string) error {
	var owner User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&owner, counterpartyID).Error; err != nil {
		return err
	}
	targets := []int64{owner.ID}
	if owner.Role == RoleAgent && owner.PartnerID != nil {
		targets = append(targets, *owner.PartnerID)
	}
	dir := "credit"
	if delta < 0 {
		dir = "debit"
	}
	for _, tid := range targets {
		var u User
		if tid == owner.ID {
			u = owner
		} else {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, tid).Error; err != nil {
				return err
			}
		}
		newBal := round2(u.Balance + delta)
		if err := tx.Model(&User{}).Where("id = ?", tid).Update("balance", newBal).Error; err != nil {
			return err
		}
		m := &BalanceTransaction{
			UserID: tid, Kind: kind, Type: dir, Status: StatusCompleted, Method: "mirror",
			Amount: round2(absf(delta)), BalanceBefore: round2(u.Balance), BalanceAfter: newBal, HeldAfter: round2(u.Held),
			Note: "settlement mirror", MirrorOf: &mirrorOf, CounterpartyID: &merchantUserID,
			MFSNumber: mfsNumber, MFSProvider: mfsProvider, MFSType: mfsType,
			RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID, ReviewedAt: ptr(time.Now()),
		}
		if err := createTxn(tx, m); err != nil {
			return err
		}
	}
	return nil
}

// -------------------------------------------------------------------------
// Instant admin adjustment
// -------------------------------------------------------------------------

func AdjustBalance(ctx context.Context, db *gorm.DB, userID int64, delta float64, note string, actorID int64) (*User, *TransactionView, error) {
	if delta == 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return nil, nil, ErrNotPending
	}
	var txnID int64
	var missing bool
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		balance, held, creditLimit, found, err := lockUser(tx, userID)
		if err != nil {
			return err
		}
		if !found {
			missing = true
			return nil
		}
		newBalance := round2(balance + delta)
		if newBalance < -creditLimit {
			return ErrOverCreditLimit
		}
		if err := tx.Model(&User{}).Where("id = ?", userID).Update("balance", newBalance).Error; err != nil {
			return err
		}
		dir, amount := "credit", delta
		if delta < 0 {
			dir, amount = "debit", -delta
		}
		bt := &BalanceTransaction{
			UserID: userID, Kind: TxnAdjustment, Type: dir, Status: StatusCompleted,
			Method: "manual", Amount: round2(amount), BalanceBefore: round2(balance), BalanceAfter: newBalance, HeldAfter: round2(held),
			Note: note, RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID, ReviewedAt: ptr(time.Now()),
		}
		if err := createTxn(tx, bt); err != nil {
			return err
		}
		txnID = bt.ID
		return nil
	})
	return finish(ctx, db, userID, txnID, missing, err)
}

// -------------------------------------------------------------------------
// Deposit request — pending credit, no movement until approved.
// -------------------------------------------------------------------------

func CreateDeposit(ctx context.Context, db *gorm.DB, userID int64, amount float64, method, mfsType, note, mfsNumber string, requestedBy int64, idemKey string) (*User, *TransactionView, error) {
	return createMove(ctx, db, userID, amount, method, mfsType, note, mfsNumber, requestedBy, idemKey, true)
}

func CreateWithdrawal(ctx context.Context, db *gorm.DB, userID int64, amount float64, method, mfsType, note, mfsNumber string, requestedBy int64, idemKey string) (*User, *TransactionView, error) {
	return createMove(ctx, db, userID, amount, method, mfsType, note, mfsNumber, requestedBy, idemKey, false)
}

func createMove(ctx context.Context, db *gorm.DB, userID int64, amount float64, method, explicitMFSType, note, mfsNumber string, requestedBy int64, idemKey string, isDeposit bool) (*User, *TransactionView, error) {
	if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return nil, nil, ErrOverCreditLimit
	}
	// Resolve the MFS cash point (agent/partner) this request routes through.
	var counterpartyID, mfsAccountID *int64
	var mfsProvider, mfsType string
	var counterpartyCommPct float64
	if strings.TrimSpace(mfsNumber) != "" {
		acc, owner, err := FindMFSByNumber(ctx, db, mfsNumber)
		if err != nil {
			return nil, nil, err
		}
		if owner.ID == userID {
			return nil, nil, ErrMFSOwnerRole
		}
		cid, aid := owner.ID, acc.ID
		counterpartyID, mfsAccountID, mfsProvider, mfsType = &cid, &aid, acc.Provider, acc.AccountType
		cpRates, err := ResolveEffectiveRates(ctx, db, *owner, acc.Provider, acc.AccountType)
		if err != nil {
			return nil, nil, err
		}
		if isDeposit {
			counterpartyCommPct = cpRates.DepositCommissionPct
		} else {
			counterpartyCommPct = cpRates.WithdrawCommissionPct
		}
	} else {
		m := strings.ToLower(strings.TrimSpace(method))
		if IsValidMFSProvider(m) {
			mfsProvider = m
		}
		t := strings.ToLower(strings.TrimSpace(explicitMFSType))
		if IsValidMFSType(t) {
			mfsType = t
		}
	}

	if idemKey != "" {
		var existing BalanceTransaction
		e := db.WithContext(ctx).Where("idempotency_key = ?", idemKey).First(&existing).Error
		if e == nil {
			u, err := FindUserByID(ctx, db, userID)
			if err != nil {
				return nil, nil, err
			}
			v, err := GetTransaction(ctx, db, existing.ID)
			return u, v, err
		} else if !errors.Is(e, gorm.ErrRecordNotFound) {
			return nil, nil, e
		}
	}

	var txnID int64
	var missing bool
	var idem *string
	if idemKey != "" {
		idem = &idemKey
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u User
		e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, userID).Error
		if errors.Is(e, gorm.ErrRecordNotFound) {
			missing = true
			return nil
		}
		if e != nil {
			return e
		}
		balance, held, creditLimit := u.Balance, u.Held, u.CreditLimit

		uRates, err := ResolveEffectiveRates(ctx, tx, u, mfsProvider, mfsType)
		if err != nil {
			return err
		}
		chargePct := uRates.WithdrawChargePct
		commPct := counterpartyCommPct
		if isDeposit {
			chargePct = uRates.DepositChargePct
		}
		if counterpartyID == nil {
			if isDeposit {
				commPct = uRates.DepositCommissionPct
			} else {
				commPct = uRates.WithdrawCommissionPct
			}
		}
		charge := round2(amount * chargePct / 100)
		commission := round2(amount * commPct / 100)
		adminProfit := round2(charge - commission)

		bt := &BalanceTransaction{
			UserID: userID, Status: StatusPending, Method: orDefault(method, "bank"),
			Amount: round2(amount), BalanceBefore: round2(balance), ChargeAmount: charge, CommissionAmount: commission, AdminProfit: adminProfit,
			Note: note, RequestedBy: &requestedBy, CreatedBy: &requestedBy,
			IdempotencyKey: idem, CounterpartyID: counterpartyID, MFSAccountID: mfsAccountID,
			MFSNumber: strings.TrimSpace(mfsNumber), MFSProvider: mfsProvider, MFSType: mfsType,
		}
		if isDeposit {
			bt.Kind, bt.Type = TxnDeposit, "credit"
			bt.BalanceAfter, bt.HeldAfter = round2(balance), round2(held)
		} else {
			totalHold := round2(amount + charge)
			newBalance := round2(balance - totalHold)
			if newBalance < -creditLimit {
				return ErrOverCreditLimit
			}
			newHeld := round2(held + totalHold)
			if err := tx.Model(&User{}).Where("id = ?", userID).
				Updates(map[string]any{"balance": newBalance, "held": newHeld}).Error; err != nil {
				return err
			}
			bt.Kind, bt.Type = TxnWithdrawal, "debit"
			bt.BalanceAfter, bt.HeldAfter = newBalance, newHeld
		}
		if err := createTxn(tx, bt); err != nil {
			return err
		}
		txnID = bt.ID
		return nil
	})
	return finish(ctx, db, userID, txnID, missing, err)
}

// -------------------------------------------------------------------------
// Review actions
// -------------------------------------------------------------------------

func ApproveTransaction(ctx context.Context, db *gorm.DB, txnID, reviewerID int64) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var bt BalanceTransaction
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&bt, txnID).Error; e != nil {
			if errors.Is(e, gorm.ErrRecordNotFound) {
				return ErrTxnNotFound
			}
			return e
		}
		if bt.Status != StatusPending {
			return ErrNotPending
		}
		userID = bt.UserID
		balance, held, _, found, err := lockUser(tx, bt.UserID)
		if err != nil {
			return err
		}
		if !found {
			return ErrTxnNotFound
		}
		var newBalance, newHeld float64
		updates := map[string]any{
			"status": StatusCompleted, "reviewed_by": reviewerID, "reviewed_at": time.Now(),
		}
		switch bt.Kind {
		case TxnDeposit:
			netCredit := round2(bt.Amount - bt.ChargeAmount)
			newBalance, newHeld = round2(balance+netCredit), round2(held)
			updates["balance_before"] = round2(balance)
		case TxnWithdrawal:
			totalHold := round2(bt.Amount + bt.ChargeAmount)
			newBalance, newHeld = round2(balance), round2(held-totalHold)
		default:
			return ErrNotPending
		}
		if err := tx.Model(&User{}).Where("id = ?", bt.UserID).
			Updates(map[string]any{"balance": newBalance, "held": newHeld}).Error; err != nil {
			return err
		}
		updates["balance_after"] = newBalance
		updates["held_after"] = newHeld
		if err := tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(updates).Error; err != nil {
			return err
		}
		// Mirror the settlement onto the agent/partner cash point (opposite sign + commission).
		if bt.CounterpartyID != nil {
			mirrorDelta := round2(-bt.Amount + bt.CommissionAmount)
			if bt.Kind == TxnWithdrawal {
				mirrorDelta = round2(bt.Amount + bt.CommissionAmount)
			}
			if err := postMirrors(tx, *bt.CounterpartyID, mirrorDelta, bt.Kind, bt.ID, bt.UserID, reviewerID, bt.MFSNumber, bt.MFSProvider, bt.MFSType); err != nil {
				return err
			}
		}
		return nil
	})
	return finish(ctx, db, userID, txnID, false, err)
}

func RejectTransaction(ctx context.Context, db *gorm.DB, txnID, reviewerID int64, reason string) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var bt BalanceTransaction
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&bt, txnID).Error; e != nil {
			if errors.Is(e, gorm.ErrRecordNotFound) {
				return ErrTxnNotFound
			}
			return e
		}
		if bt.Status != StatusPending {
			return ErrNotPending
		}
		userID = bt.UserID
		balance, held, _, found, err := lockUser(tx, bt.UserID)
		if err != nil {
			return err
		}
		if !found {
			return ErrTxnNotFound
		}
		newBalance, newHeld := round2(balance), round2(held)
		if bt.Kind == TxnWithdrawal {
			totalHold := round2(bt.Amount + bt.ChargeAmount)
			newBalance, newHeld = round2(balance+totalHold), round2(held-totalHold)
			if err := tx.Model(&User{}).Where("id = ?", bt.UserID).
				Updates(map[string]any{"balance": newBalance, "held": newHeld}).Error; err != nil {
				return err
			}
		}
		note := bt.Note
		if reason != "" {
			note = strings.TrimSpace(note + " · rejected: " + reason)
		}
		return tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(map[string]any{
			"status": StatusFailed, "balance_after": newBalance, "held_after": newHeld,
			"note": note, "reviewed_by": reviewerID, "reviewed_at": time.Now(),
		}).Error
	})
	return finish(ctx, db, userID, txnID, false, err)
}

func ReverseTransaction(ctx context.Context, db *gorm.DB, txnID, actorID int64, note string) (*User, *TransactionView, error) {
	var userID, newID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var orig BalanceTransaction
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&orig, txnID).Error; e != nil {
			if errors.Is(e, gorm.ErrRecordNotFound) {
				return ErrTxnNotFound
			}
			return e
		}
		if orig.Status != StatusCompleted || orig.Kind == TxnReversal || orig.MirrorOf != nil {
			return ErrNotReversible
		}
		userID = orig.UserID
		balance, held, creditLimit, found, err := lockUser(tx, orig.UserID)
		if err != nil {
			return err
		}
		if !found {
			return ErrTxnNotFound
		}
		delta := round2(orig.Amount - orig.ChargeAmount) // credit originally added → reversing removes
		revDir := "debit"
		if orig.Type == "debit" {
			delta = -round2(orig.Amount + orig.ChargeAmount)
			revDir = "credit"
		}
		newBalance := round2(balance - delta)
		if newBalance < -creditLimit {
			return ErrOverCreditLimit
		}
		if err := tx.Model(&User{}).Where("id = ?", orig.UserID).Update("balance", newBalance).Error; err != nil {
			return err
		}
		if err := tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Update("status", StatusReversed).Error; err != nil {
			return err
		}
		rev := &BalanceTransaction{
			UserID: orig.UserID, Kind: TxnReversal, Type: revDir, Status: StatusCompleted,
			Method: "manual", Amount: round2(absf(delta)), BalanceBefore: round2(balance), BalanceAfter: newBalance, HeldAfter: round2(held),
			Note: orDefault(note, "reversal"), ReversalOf: &txnID,
			RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID, ReviewedAt: ptr(time.Now()),
		}
		if err := createTxn(tx, rev); err != nil {
			return err
		}
		// Reverse the counterparty mirror too.
		if orig.CounterpartyID != nil {
			origMirror := round2(-orig.Amount + orig.CommissionAmount)
			if orig.Kind == TxnWithdrawal {
				origMirror = round2(orig.Amount + orig.CommissionAmount)
			}
			if err := postMirrors(tx, *orig.CounterpartyID, -origMirror, TxnReversal, rev.ID, orig.UserID, actorID, orig.MFSNumber, orig.MFSProvider, orig.MFSType); err != nil {
				return err
			}
		}
		newID = rev.ID
		return nil
	})
	return finish(ctx, db, userID, newID, false, err)
}

// SetCreditLimit updates an account's credit (overdue) limit.
func SetCreditLimit(ctx context.Context, db *gorm.DB, userID int64, limit float64) (*User, error) {
	if limit < 0 {
		limit = 0
	}
	res := db.WithContext(ctx).Model(&User{}).Where("id = ?", userID).Update("credit_limit", round2(limit))
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return FindUserByID(ctx, db, userID)
}

// -------------------------------------------------------------------------
// Reads
// -------------------------------------------------------------------------

func GetTransaction(ctx context.Context, db *gorm.DB, id int64) (*TransactionView, error) {
	var v TransactionView
	e := viewQuery(ctx, db).Where("t.id = ?", id).Scan(&v).Error
	if e != nil {
		return nil, e
	}
	if v.ID == 0 {
		return nil, ErrTxnNotFound
	}
	return &v, nil
}

// TxnFilter narrows the ledger listing.
type TxnFilter struct {
	UserID *int64
	Status string
	Kind   string
	Limit  int
}

func ListTransactions(ctx context.Context, db *gorm.DB, f TxnFilter) ([]TransactionView, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	q := viewQuery(ctx, db)
	if f.UserID != nil {
		q = q.Where("t.user_id = ?", *f.UserID)
	}
	if f.Status != "" {
		q = q.Where("t.status = ?", f.Status)
	}
	if f.Kind != "" {
		q = q.Where("t.kind = ?", f.Kind)
	}
	out := []TransactionView{}
	if err := q.Order("t.id DESC").Limit(f.Limit).Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

func ListBalanceTransactions(ctx context.Context, db *gorm.DB, userID *int64, limit int) ([]TransactionView, error) {
	return ListTransactions(ctx, db, TxnFilter{UserID: userID, Limit: limit})
}

// finish resolves the (user, view, error) result shared by the mutators.
func finish(ctx context.Context, db *gorm.DB, userID, txnID int64, missing bool, err error) (*User, *TransactionView, error) {
	if err != nil {
		return nil, nil, err
	}
	if missing {
		return nil, nil, nil
	}
	user, err := FindUserByID(ctx, db, userID)
	if err != nil {
		return nil, nil, err
	}
	var view *TransactionView
	if txnID != 0 {
		view, err = GetTransaction(ctx, db, txnID)
		if err != nil {
			return nil, nil, err
		}
	}
	return user, view, nil
}

func orDefault(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

func round2(v float64) float64 {
	return float64(int64(v*100+sign(v)*0.5)) / 100
}

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}
