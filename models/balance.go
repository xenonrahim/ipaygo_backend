package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Transaction kinds.
const (
	TxnDeposit    = "deposit"    // money arriving from outside into an account
	TxnWithdrawal = "withdrawal" // money leaving an account to the outside
	TxnAdjustment = "adjustment" // instant admin correction, no review step
	TxnTransfer   = "transfer"   // internal move between two accounts (partner ⇄ agent)
	TxnReversal   = "reversal"   // compensating entry for a completed row
)

// Transaction statuses and their lifecycle.
//
//	draft ──submit──► pending ──approve──► completed ──reverse──► reversed
//	  │                  │  └───reject───► failed
//	  └──delete          └───cancel───► cancelled
const (
	StatusDraft      = "draft"
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
	StatusReversed   = "reversed"
)

// Money semantics for an account:
//
//	users.balance — spendable balance. A pending withdrawal has ALREADY left it.
//	users.held    — sum of amounts locked by pending withdrawals (amount + charge),
//	                carried for reporting; it is not subtracted from balance again.
//	credit_limit  — how far below zero balance may go.
//
// A draft moves no money at all; the hold is taken when it is submitted.

var (
	ErrOverCreditLimit = errors.New("amount exceeds available balance and credit limit")
	ErrNotPending      = errors.New("transaction is not pending")
	ErrNotReversible   = errors.New("transaction cannot be reversed")
	ErrTxnNotFound     = errors.New("transaction not found")
	ErrInvalidAmount   = errors.New("amount must be a positive number")
	ErrNotDraft        = errors.New("transaction is not a draft")
	ErrNotCancellable  = errors.New("only draft or pending transactions can be cancelled")
	ErrSelfTransfer    = errors.New("cannot transfer to the same account")
	ErrNotOwnAgent     = errors.New("target account is not an agent of this partner")
)

// BalanceTransaction is the GORM model for the balance_transactions table —
// one row per money movement on one account.
type BalanceTransaction struct {
	ID        int64  `gorm:"primaryKey"`
	Reference string `gorm:"size:32;uniqueIndex"`

	// Whose ledger this row belongs to, and which way the money went.
	UserID int64  `gorm:"column:user_id;not null;index:idx_bt_user_id_desc,priority:1;index:idx_bt_user_stats,priority:1"`
	Kind   string `gorm:"size:16;not null;default:'adjustment';index:idx_bt_queue,priority:2;index:idx_bt_user_stats,priority:3"`
	Type   string `gorm:"size:16;not null"` // credit | debit
	Status string `gorm:"size:16;not null;default:'completed';index:idx_bt_queue,priority:1;index:idx_bt_user_stats,priority:2"`
	Method string `gorm:"size:24;not null;default:'manual'"`

	// Amounts. Amount is always positive; Type carries the direction.
	Amount           float64 `gorm:"type:numeric(14,2);not null"`
	ChargeAmount     float64 `gorm:"column:charge_amount;type:numeric(14,2);not null;default:0"`
	CommissionAmount float64 `gorm:"column:commission_amount;type:numeric(14,2);not null;default:0"`
	AdminProfit      float64 `gorm:"column:admin_profit;type:numeric(14,2);not null;default:0"`

	// Running balances, stamped when the row actually moves money.
	BalanceBefore float64 `gorm:"column:balance_before;type:numeric(14,2);not null;default:0"`
	BalanceAfter  float64 `gorm:"column:balance_after;type:numeric(14,2);not null;default:0"`
	HeldAfter     float64 `gorm:"column:held_after;type:numeric(14,2);not null;default:0"`

	// Notes: the requester writes Note, the reviewer writes ReviewNote.
	Note       string `gorm:"not null;default:''"`
	ReviewNote string `gorm:"column:review_note;not null;default:''"`

	// People.
	RequestedBy *int64     `gorm:"column:requested_by"`
	CreatedBy   *int64     `gorm:"column:created_by;index:idx_bt_author,priority:1"`
	ReviewedBy  *int64     `gorm:"column:reviewed_by"`
	SubmittedAt *time.Time `gorm:"column:submitted_at"`
	ReviewedAt  *time.Time `gorm:"column:reviewed_at"`
	SettledAt   *time.Time `gorm:"column:settled_at"`

	// Links to other rows / accounts.
	ReversalOf     *int64  `gorm:"column:reversal_of"`           // this row undoes that one
	MirrorOf       *int64  `gorm:"column:mirror_of"`             // cash-point settlement of that one
	LinkedID       *int64  `gorm:"column:linked_id"`             // the other leg of a transfer
	CounterpartyID *int64  `gorm:"column:counterparty_id;index"` // the other account involved
	IdempotencyKey *string `gorm:"column:idempotency_key;uniqueIndex"`

	// The MFS cash point the money routed through.
	MFSAccountID   *int64 `gorm:"column:mfs_account_id"`
	MFSNumber      string `gorm:"column:mfs_number;size:24;not null;default:''"`
	MFSProvider    string `gorm:"column:mfs_provider;size:16;not null;default:''"`
	MFSType        string `gorm:"column:mfs_type;size:16;not null;default:''"`
	AggregatorCode       string `gorm:"column:aggregator_code;size:48;not null;default:''"`
	FromNumber           string `gorm:"column:from_number;size:32;not null;default:''"`
	UpstreamTrxID        string `gorm:"column:upstream_trxid;size:80;index;not null;default:''"`
	UpstreamHTTPStatus   int    `gorm:"column:upstream_http_status;not null;default:0"`
	UpstreamCurl         string `gorm:"column:upstream_curl;type:text;not null;default:''"`
	UpstreamRequestBody  string `gorm:"column:upstream_request_body;type:text;not null;default:''"`
	UpstreamResponseBody string `gorm:"column:upstream_response_body;type:text;not null;default:''"`

	CreatedAt time.Time `gorm:"index:idx_bt_user_id_desc,priority:2,sort:desc;index:idx_bt_queue,priority:3,sort:desc"`
}

func (BalanceTransaction) TableName() string { return "balance_transactions" }

// IsDraft reports whether the row is still an unsubmitted draft.
func (bt BalanceTransaction) IsDraft() bool { return bt.Status == StatusDraft }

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
	ChargeAmount     float64    `gorm:"column:charge_amount" json:"charge_amount"`
	CommissionAmount float64    `gorm:"column:commission_amount" json:"commission_amount"`
	AdminProfit      float64    `gorm:"column:admin_profit" json:"admin_profit"`
	NetAmount        float64    `gorm:"column:net_amount" json:"net_amount"`
	BalanceBefore    float64    `gorm:"column:balance_before" json:"balance_before"`
	BalanceAfter     float64    `gorm:"column:balance_after" json:"balance_after"`
	HeldAfter        float64    `gorm:"column:held_after" json:"held_after"`
	Note             string     `gorm:"column:note" json:"note"`
	ReviewNote       string     `gorm:"column:review_note" json:"review_note"`
	ReversalOf       *int64     `gorm:"column:reversal_of" json:"reversal_of,omitempty"`
	MirrorOf         *int64     `gorm:"column:mirror_of" json:"mirror_of,omitempty"`
	LinkedID         *int64     `gorm:"column:linked_id" json:"linked_id,omitempty"`
	RequestedBy      *int64     `gorm:"column:requested_by" json:"requested_by,omitempty"`
	RequestedName    *string    `gorm:"column:requested_by_name" json:"requested_by_name,omitempty"`
	CreatedBy        *int64     `gorm:"column:created_by" json:"created_by,omitempty"`
	CreatedByName    *string    `gorm:"column:created_by_name" json:"created_by_name,omitempty"`
	ReviewedBy       *int64     `gorm:"column:reviewed_by" json:"reviewed_by,omitempty"`
	ReviewedName     *string    `gorm:"column:reviewed_by_name" json:"reviewed_by_name,omitempty"`
	SubmittedAt      *time.Time `gorm:"column:submitted_at" json:"submitted_at,omitempty"`
	ReviewedAt       *time.Time `gorm:"column:reviewed_at" json:"reviewed_at,omitempty"`
	SettledAt        *time.Time `gorm:"column:settled_at" json:"settled_at,omitempty"`
	CounterpartyID   *int64     `gorm:"column:counterparty_id" json:"counterparty_id,omitempty"`
	CounterpartyName *string    `gorm:"column:counterparty_name" json:"counterparty_name,omitempty"`
	CounterpartyRole *string    `gorm:"column:counterparty_role" json:"counterparty_role,omitempty"`
	MFSNumber        string     `gorm:"column:mfs_number" json:"mfs_number,omitempty"`
	MFSProvider      string     `gorm:"column:mfs_provider" json:"mfs_provider,omitempty"`
	MFSType          string     `gorm:"column:mfs_type" json:"mfs_type,omitempty"`
	FromNumber       string     `gorm:"column:from_number" json:"from_number,omitempty"`
	TrxID            string     `gorm:"column:trx_id" json:"trx_id,omitempty"`
	CreatedAt        time.Time  `gorm:"column:created_at" json:"created_at"`
}

// net_amount is what the account actually gains (credit) or gives up (debit):
// a credit nets the charge off the amount, a debit adds it on top.
const viewSelect = `
	t.id, t.reference, t.user_id, u.name AS user_name, u.role AS user_role,
	t.kind, t.type, t.status, t.method,
	t.amount::float8 AS amount,
	t.charge_amount::float8 AS charge_amount, t.commission_amount::float8 AS commission_amount, t.admin_profit::float8 AS admin_profit,
	(CASE WHEN t.type = 'debit' THEN t.amount + t.charge_amount ELSE t.amount - t.charge_amount END)::float8 AS net_amount,
	t.balance_before::float8 AS balance_before, t.balance_after::float8 AS balance_after, t.held_after::float8 AS held_after,
	t.note, t.review_note,
	t.reversal_of, t.mirror_of, t.linked_id,
	t.requested_by, rq.name AS requested_by_name,
	t.created_by, cb.name AS created_by_name,
	t.reviewed_by, rv.name AS reviewed_by_name,
	t.submitted_at, t.reviewed_at, t.settled_at,
	t.counterparty_id, cp.name AS counterparty_name, cp.role AS counterparty_role,
	t.mfs_number, t.mfs_provider, t.mfs_type,
	COALESCE(NULLIF(t.from_number, ''), (SELECT ps.from_number FROM payment_sessions ps WHERE ps.transaction_id = t.id ORDER BY ps.id DESC LIMIT 1), (SELECT m.number FROM mfs_accounts m WHERE m.id = t.mfs_account_id LIMIT 1), (SELECT NULLIF(orig.from_number, '') FROM balance_transactions orig WHERE orig.id = t.mirror_of LIMIT 1), (SELECT ps.from_number FROM payment_sessions ps WHERE ps.transaction_id = t.mirror_of ORDER BY ps.id DESC LIMIT 1), (SELECT m.number FROM balance_transactions orig JOIN mfs_accounts m ON m.id = orig.mfs_account_id WHERE orig.id = t.mirror_of LIMIT 1), '') AS from_number,
	COALESCE(NULLIF(t.upstream_trxid, ''), (SELECT ps.trx_id FROM payment_sessions ps WHERE ps.transaction_id = t.id ORDER BY ps.id DESC LIMIT 1), (SELECT NULLIF(orig.upstream_trxid, '') FROM balance_transactions orig WHERE orig.id = t.mirror_of LIMIT 1), (SELECT ps.trx_id FROM payment_sessions ps WHERE ps.transaction_id = t.mirror_of ORDER BY ps.id DESC LIMIT 1), '') AS trx_id,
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

// -------------------------------------------------------------------------
// Row helpers
// -------------------------------------------------------------------------

// lockUserRow locks a user row FOR UPDATE and returns it.
func lockUserRow(tx *gorm.DB, userID int64) (*User, error) {
	var u User
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// lockUser locks a user row inside a transaction and returns current balances.
func lockUser(tx *gorm.DB, userID int64) (balance, held, creditLimit float64, found bool, err error) {
	u, err := lockUserRow(tx, userID)
	if err != nil || u == nil {
		return 0, 0, 0, false, err
	}
	return u.Balance, u.Held, u.CreditLimit, true, nil
}

// lockTxn locks a ledger row FOR UPDATE.
func lockTxn(tx *gorm.DB, txnID int64) (*BalanceTransaction, error) {
	var bt BalanceTransaction
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&bt, txnID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrTxnNotFound
		}
		return nil, err
	}
	return &bt, nil
}

// setBalance writes a user's balance (and held, when given) inside a tx.
func setBalance(tx *gorm.DB, userID int64, balance float64, held *float64) error {
	fields := map[string]any{"balance": round2(balance)}
	if held != nil {
		fields["held"] = round2(*held)
	}
	return tx.Model(&User{}).Where("id = ?", userID).Updates(fields).Error
}

// txnReference builds the human-facing reference, e.g. DEP-251212-00042.
func txnReference(kind string, id int64, at time.Time) string {
	prefix := "TXN"
	switch kind {
	case TxnDeposit:
		prefix = "DEP"
	case TxnWithdrawal:
		prefix = "WDR"
	case TxnAdjustment:
		prefix = "ADJ"
	case TxnTransfer:
		prefix = "TRF"
	case TxnReversal:
		prefix = "REV"
	}
	if at.IsZero() {
		at = time.Now()
	}
	return fmt.Sprintf("%s-%s-%06d", prefix, at.Format("060102"), id)
}

// createTxn inserts a ledger row and stamps its reference (within tx).
func createTxn(tx *gorm.DB, bt *BalanceTransaction) error {
	if err := tx.Create(bt).Error; err != nil {
		return err
	}
	bt.Reference = txnReference(bt.Kind, bt.ID, bt.CreatedAt)
	return tx.Model(bt).Update("reference", bt.Reference).Error
}

func ptr[T any](v T) *T { return &v }

func absf(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func validAmount(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// -------------------------------------------------------------------------
// Charge resolution
// -------------------------------------------------------------------------

// moveSpec is everything a deposit/withdrawal needs beyond its amount: which
// cash point it routes through and what the charge split comes to.
type moveSpec struct {
	CounterpartyID *int64
	MFSAccountID   *int64
	MFSProvider    string
	MFSType        string
	Charge         float64
	Commission     float64
	AdminProfit    float64
}

// resolveMove prices a move at today's rates. It is called when a request is
// created and again when a draft is submitted, so a draft that sits for a week
// settles at the rates in force on the day it goes in for review.
func resolveMove(ctx context.Context, db *gorm.DB, u User, amount float64, method, explicitMFSType, mfsNumber string, isDeposit bool) (*moveSpec, error) {
	spec := &moveSpec{}
	var counterpartyCommPct float64
	haveCounterpartyRate := false

	if isDeposit && strings.TrimSpace(mfsNumber) != "" {
		acc, owner, err := FindMFSByNumber(ctx, db, mfsNumber)
		if err != nil {
			return nil, err
		}
		if owner.ID == u.ID {
			return nil, ErrMFSOwnerRole
		}
		spec.CounterpartyID = ptr(owner.ID)
		spec.MFSAccountID = ptr(acc.ID)
		spec.MFSProvider, spec.MFSType = acc.Provider, acc.AccountType

		cpRates, err := ResolveEffectiveRates(ctx, db, *owner, acc.Provider, acc.AccountType)
		if err != nil {
			return nil, err
		}
		counterpartyCommPct = cpRates.WithdrawCommissionPct
		if isDeposit {
			counterpartyCommPct = cpRates.DepositCommissionPct
		}
		haveCounterpartyRate = true
	} else {
		if m := strings.ToLower(strings.TrimSpace(method)); IsValidMFSProvider(m) {
			spec.MFSProvider = m
		}
		if t := strings.ToLower(strings.TrimSpace(explicitMFSType)); IsValidMFSType(t) {
			spec.MFSType = t
		}
	}

	uRates, err := ResolveEffectiveRates(ctx, db, u, spec.MFSProvider, spec.MFSType)
	if err != nil {
		return nil, err
	}
	chargePct, commPct := uRates.WithdrawChargePct, uRates.WithdrawCommissionPct
	if isDeposit {
		chargePct, commPct = uRates.DepositChargePct, uRates.DepositCommissionPct
	}
	if haveCounterpartyRate {
		commPct = counterpartyCommPct
	}

	spec.Charge = round2(amount * chargePct / 100)
	spec.Commission = round2(amount * commPct / 100)
	spec.AdminProfit = round2(spec.Charge - spec.Commission)
	return spec, nil
}

// AssignTransactionMFS binds a selected system MFS SIM to an existing transaction and
// recalculates counterparty_id, commission_amount, and admin_profit from the SIM owner's rates.
func AssignTransactionMFS(ctx context.Context, db *gorm.DB, txnID, mfsAccountID int64) error {
	var acc MFSAccount
	if err := db.WithContext(ctx).First(&acc, mfsAccountID).Error; err != nil {
		return err
	}
	var owner User
	if err := db.WithContext(ctx).First(&owner, acc.UserID).Error; err != nil {
		return err
	}
	var bt BalanceTransaction
	if err := db.WithContext(ctx).First(&bt, txnID).Error; err != nil {
		return err
	}

	updates := map[string]any{
		"mfs_account_id": acc.ID,
	}
	if owner.ID != bt.UserID {
		cpRates, err := ResolveEffectiveRates(ctx, db, owner, acc.Provider, acc.AccountType)
		if err != nil {
			return err
		}
		commPct := cpRates.WithdrawCommissionPct
		if bt.Kind == TxnDeposit {
			commPct = cpRates.DepositCommissionPct
		}
		commission := round2(bt.Amount * commPct / 100)
		adminProfit := round2(bt.ChargeAmount - commission)
		updates["counterparty_id"] = owner.ID
		updates["commission_amount"] = commission
		updates["admin_profit"] = adminProfit
	}
	return db.WithContext(ctx).Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(updates).Error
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
	now := time.Now()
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
		if err := setBalance(tx, tid, newBal, nil); err != nil {
			return err
		}
		m := &BalanceTransaction{
			UserID: tid, Kind: kind, Type: dir, Status: StatusCompleted, Method: "mirror",
			Amount: round2(absf(delta)), BalanceBefore: round2(u.Balance), BalanceAfter: newBal, HeldAfter: round2(u.Held),
			Note: "settlement mirror", MirrorOf: &mirrorOf, CounterpartyID: &merchantUserID,
			MFSNumber: mfsNumber, MFSProvider: mfsProvider, MFSType: mfsType,
			RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID,
			ReviewedAt: &now, SettledAt: &now,
		}
		if err := createTxn(tx, m); err != nil {
			return err
		}
	}
	return nil
}

// creditPartnerCommissionMargin credits (partnerCommissionPct - agentCommissionPct)
// of a completed deposit/withdrawal to the agent's parent partner as a separate
// commission ledger entry and returns the credited margin amount.
func creditPartnerCommissionMargin(ctx context.Context, tx *gorm.DB, bt *BalanceTransaction, actorID int64) (float64, error) {
	if bt.CounterpartyID == nil || (bt.Kind != TxnDeposit && bt.Kind != TxnWithdrawal) {
		return 0, nil
	}
	var agent User
	if err := tx.First(&agent, *bt.CounterpartyID).Error; err != nil {
		return 0, err
	}
	if agent.Role != RoleAgent || agent.PartnerID == nil {
		return 0, nil
	}
	var partner User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&partner, *agent.PartnerID).Error; err != nil {
		return 0, err
	}
	if partner.Role != RolePartner {
		return 0, nil
	}
	partnerRates, err := ResolveEffectiveRates(ctx, tx, partner, bt.MFSProvider, bt.MFSType)
	if err != nil {
		return 0, err
	}
	partnerPct := partnerRates.WithdrawCommissionPct
	if bt.Kind == TxnDeposit {
		partnerPct = partnerRates.DepositCommissionPct
	}
	partnerGross := round2(bt.Amount * partnerPct / 100)
	margin := round2(partnerGross - bt.CommissionAmount)
	if margin <= 0 {
		return 0, nil
	}
	newBal := round2(partner.Balance + margin)
	if err := setBalance(tx, partner.ID, newBal, nil); err != nil {
		return 0, err
	}
	now := time.Now()
	entry := &BalanceTransaction{
		UserID:           partner.ID,
		Kind:             TxnAdjustment,
		Type:             "credit",
		Status:           StatusCompleted,
		Method:           "commission",
		Amount:           margin,
		CommissionAmount: margin,
		BalanceBefore:    round2(partner.Balance),
		BalanceAfter:     newBal,
		HeldAfter:        round2(partner.Held),
		Note:             fmt.Sprintf("partner commission margin (%.2f%%)", partnerPct),
		MirrorOf:         &bt.ID,
		CounterpartyID:   &agent.ID,
		MFSNumber:        bt.MFSNumber,
		MFSProvider:      bt.MFSProvider,
		MFSType:          bt.MFSType,
		RequestedBy:      &actorID,
		CreatedBy:        &actorID,
		ReviewedBy:       &actorID,
		ReviewedAt:       &now,
		SettledAt:        &now,
	}
	if err := createTxn(tx, entry); err != nil {
		return 0, err
	}
	return margin, nil
}

// reversePartnerCommissionMargin reverses any partner commission margin entry
// previously credited for origID.
func reversePartnerCommissionMargin(tx *gorm.DB, origID, revID, actorID int64) error {
	var commEntries []BalanceTransaction
	if err := tx.Where("mirror_of = ? AND method = ? AND status = ?", origID, "commission", StatusCompleted).
		Find(&commEntries).Error; err != nil {
		return err
	}
	now := time.Now()
	for _, ce := range commEntries {
		var partner User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&partner, ce.UserID).Error; err != nil {
			return err
		}
		newBal := round2(partner.Balance - ce.Amount)
		if err := setBalance(tx, partner.ID, newBal, nil); err != nil {
			return err
		}
		revEntry := &BalanceTransaction{
			UserID:           partner.ID,
			Kind:             TxnReversal,
			Type:             "debit",
			Status:           StatusCompleted,
			Method:           "commission",
			Amount:           ce.Amount,
			CommissionAmount: -ce.Amount,
			BalanceBefore:    round2(partner.Balance),
			BalanceAfter:     newBal,
			HeldAfter:        round2(partner.Held),
			Note:             "partner commission reversal",
			ReversalOf:       &ce.ID,
			MirrorOf:         &revID,
			CounterpartyID:   ce.CounterpartyID,
			MFSNumber:        ce.MFSNumber,
			MFSProvider:      ce.MFSProvider,
			MFSType:          ce.MFSType,
			RequestedBy:      &actorID,
			CreatedBy:        &actorID,
			ReviewedBy:       &actorID,
			ReviewedAt:       &now,
			SettledAt:        &now,
		}
		if err := createTxn(tx, revEntry); err != nil {
			return err
		}
	}
	return nil
}

// -------------------------------------------------------------------------
// Instant admin adjustment
// -------------------------------------------------------------------------

func AdjustBalance(ctx context.Context, db *gorm.DB, userID int64, delta float64, note string, actorID int64) (*User, *TransactionView, error) {
	if !validAmount(absf(delta)) {
		return nil, nil, ErrInvalidAmount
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
		if err := setBalance(tx, userID, newBalance, nil); err != nil {
			return err
		}
		dir, amount := "credit", delta
		if delta < 0 {
			dir, amount = "debit", -delta
		}
		now := time.Now()
		bt := &BalanceTransaction{
			UserID: userID, Kind: TxnAdjustment, Type: dir, Status: StatusCompleted,
			Method: "manual", Amount: round2(amount), BalanceBefore: round2(balance), BalanceAfter: newBalance, HeldAfter: round2(held),
			Note: note, RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID,
			ReviewedAt: &now, SettledAt: &now,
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
// Internal transfer — a partner funding (or clawing back from) its own agent.
// Settles instantly: no outside money is involved, so there is nothing to verify.
// -------------------------------------------------------------------------

// TransferResult carries both sides of a transfer plus the credited leg.
type TransferResult struct {
	From *User            `json:"from"`
	To   *User            `json:"to"`
	Txn  *TransactionView `json:"transaction"`
}

// Transfer moves amount from fromID to toID, writing one ledger row per side
// and linking the two. Both rows land completed.
func Transfer(ctx context.Context, db *gorm.DB, fromID, toID int64, amount float64, note string, actorID int64) (*TransferResult, error) {
	if !validAmount(amount) {
		return nil, ErrInvalidAmount
	}
	if fromID == toID {
		return nil, ErrSelfTransfer
	}
	amount = round2(amount)

	var creditTxnID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock in id order so two concurrent transfers cannot deadlock.
		first, second := fromID, toID
		if second < first {
			first, second = second, first
		}
		locked := map[int64]*User{}
		for _, id := range []int64{first, second} {
			u, err := lockUserRow(tx, id)
			if err != nil {
				return err
			}
			if u == nil {
				return ErrTxnNotFound
			}
			locked[id] = u
		}
		from, to := locked[fromID], locked[toID]

		fromBalance := round2(from.Balance - amount)
		if fromBalance < -from.CreditLimit {
			return ErrOverCreditLimit
		}
		toBalance := round2(to.Balance + amount)

		if err := setBalance(tx, fromID, fromBalance, nil); err != nil {
			return err
		}
		if err := setBalance(tx, toID, toBalance, nil); err != nil {
			return err
		}

		now := time.Now()
		debit := &BalanceTransaction{
			UserID: fromID, Kind: TxnTransfer, Type: "debit", Status: StatusCompleted, Method: "internal",
			Amount: amount, BalanceBefore: round2(from.Balance), BalanceAfter: fromBalance, HeldAfter: round2(from.Held),
			Note: note, CounterpartyID: &toID,
			RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID,
			ReviewedAt: &now, SettledAt: &now,
		}
		if err := createTxn(tx, debit); err != nil {
			return err
		}
		credit := &BalanceTransaction{
			UserID: toID, Kind: TxnTransfer, Type: "credit", Status: StatusCompleted, Method: "internal",
			Amount: amount, BalanceBefore: round2(to.Balance), BalanceAfter: toBalance, HeldAfter: round2(to.Held),
			Note: note, CounterpartyID: &fromID, LinkedID: &debit.ID,
			RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID,
			ReviewedAt: &now, SettledAt: &now,
		}
		if err := createTxn(tx, credit); err != nil {
			return err
		}
		if err := tx.Model(&BalanceTransaction{}).Where("id = ?", debit.ID).
			Update("linked_id", credit.ID).Error; err != nil {
			return err
		}
		creditTxnID = credit.ID
		return nil
	})
	if err != nil {
		return nil, err
	}

	from, err := FindUserByID(ctx, db, fromID)
	if err != nil {
		return nil, err
	}
	to, err := FindUserByID(ctx, db, toID)
	if err != nil {
		return nil, err
	}
	view, err := GetTransaction(ctx, db, creditTxnID)
	if err != nil {
		return nil, err
	}
	return &TransferResult{From: from, To: to, Txn: view}, nil
}

// -------------------------------------------------------------------------
// Deposit / withdrawal requests
//
// A deposit moves nothing until it is approved. A withdrawal takes its hold
// the moment it is submitted, so the same money cannot be requested twice.
// Saved as a draft, neither moves anything.
// -------------------------------------------------------------------------

// MoveInput describes a requested deposit or withdrawal.
type MoveInput struct {
	UserID         int64
	Amount         float64
	Method         string
	MFSType        string
	MFSNumber      string
	Note           string
	RequestedBy    int64
	IdempotencyKey string
	AsDraft        bool
}

func CreateDeposit(ctx context.Context, db *gorm.DB, in MoveInput) (*User, *TransactionView, error) {
	return createMove(ctx, db, in, true)
}

func CreateWithdrawal(ctx context.Context, db *gorm.DB, in MoveInput) (*User, *TransactionView, error) {
	return createMove(ctx, db, in, false)
}

func createMove(ctx context.Context, db *gorm.DB, in MoveInput, isDeposit bool) (*User, *TransactionView, error) {
	if !validAmount(in.Amount) {
		return nil, nil, ErrInvalidAmount
	}

	if in.IdempotencyKey != "" {
		var existing BalanceTransaction
		e := db.WithContext(ctx).Where("idempotency_key = ?", in.IdempotencyKey).First(&existing).Error
		if e == nil {
			u, err := FindUserByID(ctx, db, in.UserID)
			if err != nil {
				return nil, nil, err
			}
			v, err := GetTransaction(ctx, db, existing.ID)
			return u, v, err
		} else if !errors.Is(e, gorm.ErrRecordNotFound) {
			return nil, nil, e
		}
	}

	var idem *string
	if in.IdempotencyKey != "" {
		idem = &in.IdempotencyKey
	}

	var txnID int64
	var missing bool
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		u, err := lockUserRow(tx, in.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			missing = true
			return nil
		}

		kind, dir := TxnWithdrawal, "debit"
		if isDeposit {
			kind, dir = TxnDeposit, "credit"
		}
		bt := &BalanceTransaction{
			UserID: in.UserID, Kind: kind, Type: dir, Status: StatusDraft,
			Method: orDefault(in.Method, "bank"), Amount: round2(in.Amount),
			BalanceBefore: round2(u.Balance), BalanceAfter: round2(u.Balance), HeldAfter: round2(u.Held),
			Note: in.Note, RequestedBy: &in.RequestedBy, CreatedBy: &in.RequestedBy,
			IdempotencyKey: idem,
			MFSNumber:      strings.TrimSpace(in.MFSNumber),
		}

		if in.AsDraft {
			if !isDeposit && u.Role == RoleMerchant && (u.Balance <= 0 || round2(bt.Amount) > round2(u.Balance)) {
				return ErrOverCreditLimit
			}
			// A draft is priced on submit; leave the money and the rates alone.
			if m := strings.ToLower(strings.TrimSpace(in.Method)); IsValidMFSProvider(m) {
				bt.MFSProvider = m
			}
			if t := strings.ToLower(strings.TrimSpace(in.MFSType)); IsValidMFSType(t) {
				bt.MFSType = t
			}
			if err := createTxn(tx, bt); err != nil {
				return err
			}
			txnID = bt.ID
			return nil
		}

		spec, err := resolveMove(ctx, tx, *u, bt.Amount, in.Method, in.MFSType, in.MFSNumber, isDeposit)
		if err != nil {
			return err
		}
		applySpec(bt, spec)
		if shouldRouteViaAggregator(ctx, tx, bt.MFSProvider) {
			bt.Status = StatusProcessing
		} else {
			bt.Status = StatusPending
		}
		bt.SubmittedAt = ptr(time.Now())

		if !isDeposit {
			if err := holdForWithdrawal(tx, u, bt); err != nil {
				return err
			}
		}
		if err := createTxn(tx, bt); err != nil {
			return err
		}
		txnID = bt.ID
		return nil
	})
	return finish(ctx, db, in.UserID, txnID, missing, err)
}

// shouldRouteViaAggregator reports whether gateway forwarding is enabled and an
// active upstream aggregator supports the requested MFS channel.
func shouldRouteViaAggregator(ctx context.Context, tx *gorm.DB, provider string) bool {
	routingRaw, err := GetPlatformSetting(ctx, tx, "gateway_routing", `{"autoForward":true}`)
	if err == nil && routingRaw != "" {
		var r struct {
			AutoForward bool `json:"autoForward"`
		}
		if json.Unmarshal([]byte(routingRaw), &r) == nil && !r.AutoForward {
			return false
		}
	}
	var aggs []Aggregator
	if err := tx.WithContext(ctx).Where("active = ?", true).Find(&aggs).Error; err != nil || len(aggs) == 0 {
		return false
	}
	if provider == "" {
		return true
	}
	for _, a := range aggs {
		for _, ch := range a.Channels {
			if strings.EqualFold(ch, provider) {
				return true
			}
		}
	}
	return false
}

// applySpec copies resolved routing and charge figures onto a row.
func applySpec(bt *BalanceTransaction, spec *moveSpec) {
	bt.CounterpartyID = spec.CounterpartyID
	bt.MFSAccountID = spec.MFSAccountID
	bt.MFSProvider, bt.MFSType = spec.MFSProvider, spec.MFSType
	bt.ChargeAmount, bt.CommissionAmount, bt.AdminProfit = spec.Charge, spec.Commission, spec.AdminProfit
}

// holdForWithdrawal moves amount+charge out of the account's spendable balance
// and into held, and stamps the resulting figures on the row.
func holdForWithdrawal(tx *gorm.DB, u *User, bt *BalanceTransaction) error {
	totalHold := round2(bt.Amount + bt.ChargeAmount)
	newBalance := round2(u.Balance - totalHold)
	if u.Role == RoleMerchant {
		if u.Balance <= 0 || newBalance < 0 {
			return ErrOverCreditLimit
		}
	} else if newBalance < -u.CreditLimit {
		return ErrOverCreditLimit
	}
	newHeld := round2(u.Held + totalHold)
	if err := setBalance(tx, u.ID, newBalance, &newHeld); err != nil {
		return err
	}
	bt.BalanceBefore, bt.BalanceAfter, bt.HeldAfter = round2(u.Balance), newBalance, newHeld
	return nil
}

// releaseHold gives a withdrawal's held money back to the account.
func releaseHold(tx *gorm.DB, u *User, bt *BalanceTransaction) (newBalance, newHeld float64, err error) {
	totalHold := round2(bt.Amount + bt.ChargeAmount)
	newBalance, newHeld = round2(u.Balance+totalHold), round2(u.Held-totalHold)
	if err := setBalance(tx, u.ID, newBalance, &newHeld); err != nil {
		return 0, 0, err
	}
	return newBalance, newHeld, nil
}

// -------------------------------------------------------------------------
// Draft handling
// -------------------------------------------------------------------------

// DraftPatch holds the editable fields of a draft; nil means "leave alone".
type DraftPatch struct {
	Amount    *float64
	Method    *string
	MFSType   *string
	MFSNumber *string
	Note      *string
}

// UpdateDraft edits an unsubmitted draft. Nothing is priced here — the rates
// are applied when the draft is submitted.
func UpdateDraft(ctx context.Context, db *gorm.DB, txnID int64, patch DraftPatch) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bt, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if !bt.IsDraft() {
			return ErrNotDraft
		}
		userID = bt.UserID

		fields := map[string]any{}
		if patch.Amount != nil {
			if !validAmount(*patch.Amount) {
				return ErrInvalidAmount
			}
			fields["amount"] = round2(*patch.Amount)
		}
		if patch.Method != nil {
			fields["method"] = orDefault(*patch.Method, "bank")
			m := strings.ToLower(strings.TrimSpace(*patch.Method))
			fields["mfs_provider"] = ""
			if IsValidMFSProvider(m) {
				fields["mfs_provider"] = m
			}
		}
		if patch.MFSType != nil {
			t := strings.ToLower(strings.TrimSpace(*patch.MFSType))
			fields["mfs_type"] = ""
			if IsValidMFSType(t) {
				fields["mfs_type"] = t
			}
		}
		if patch.MFSNumber != nil {
			fields["mfs_number"] = strings.TrimSpace(*patch.MFSNumber)
		}
		if patch.Note != nil {
			fields["note"] = *patch.Note
		}
		if len(fields) == 0 {
			return nil
		}
		return tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(fields).Error
	})
	return finish(ctx, db, userID, txnID, false, err)
}

// SubmitDraft prices a draft at today's rates, takes the hold if it is a
// withdrawal, and moves it into the review queue.
func SubmitDraft(ctx context.Context, db *gorm.DB, txnID, actorID int64) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bt, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if !bt.IsDraft() {
			return ErrNotDraft
		}
		userID = bt.UserID
		u, err := lockUserRow(tx, bt.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			return ErrTxnNotFound
		}

		isDeposit := bt.Kind == TxnDeposit
		spec, err := resolveMove(ctx, tx, *u, bt.Amount, bt.Method, bt.MFSType, bt.MFSNumber, isDeposit)
		if err != nil {
			return err
		}
		applySpec(bt, spec)

		bt.BalanceBefore, bt.BalanceAfter, bt.HeldAfter = round2(u.Balance), round2(u.Balance), round2(u.Held)
		if !isDeposit {
			if err := holdForWithdrawal(tx, u, bt); err != nil {
				return err
			}
		}
		nextStatus := StatusPending
		if shouldRouteViaAggregator(ctx, tx, bt.MFSProvider) {
			nextStatus = StatusProcessing
		}
		return tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(map[string]any{
			"status": nextStatus, "submitted_at": time.Now(),
			"counterparty_id": bt.CounterpartyID, "mfs_account_id": bt.MFSAccountID,
			"mfs_provider": bt.MFSProvider, "mfs_type": bt.MFSType,
			"charge_amount": bt.ChargeAmount, "commission_amount": bt.CommissionAmount, "admin_profit": bt.AdminProfit,
			"balance_before": bt.BalanceBefore, "balance_after": bt.BalanceAfter, "held_after": bt.HeldAfter,
			"requested_by": actorID,
		}).Error
	})
	return finish(ctx, db, userID, txnID, false, err)
}

// DeleteDraft discards a draft. Only drafts can be deleted; every other row
// stays in the ledger for good and is undone with a reversal instead.
func DeleteDraft(ctx context.Context, db *gorm.DB, txnID int64) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bt, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if !bt.IsDraft() {
			return ErrNotDraft
		}
		return tx.Delete(&BalanceTransaction{}, txnID).Error
	})
}

// CancelTransaction withdraws a draft or pending request, releasing any hold.
func CancelTransaction(ctx context.Context, db *gorm.DB, txnID, actorID int64, reason string) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bt, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if bt.Status != StatusPending && bt.Status != StatusProcessing && bt.Status != StatusDraft {
			return ErrNotCancellable
		}
		userID = bt.UserID
		u, err := lockUserRow(tx, bt.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			return ErrTxnNotFound
		}
		newBalance, newHeld := round2(u.Balance), round2(u.Held)
		if (bt.Status == StatusPending || bt.Status == StatusProcessing) && bt.Kind == TxnWithdrawal {
			if newBalance, newHeld, err = releaseHold(tx, u, bt); err != nil {
				return err
			}
		}
		now := time.Now()
		return tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(map[string]any{
			"status": StatusCancelled, "balance_after": newBalance, "held_after": newHeld,
			"review_note": reason, "reviewed_by": actorID, "reviewed_at": now, "settled_at": now,
		}).Error
	})
	return finish(ctx, db, userID, txnID, false, err)
}

// -------------------------------------------------------------------------
// Review actions
// -------------------------------------------------------------------------

// ApproveTransaction settles a pending request and mirrors it onto the cash
// point it routed through. The reviewer's note is kept separate from the
// requester's.
func ApproveTransaction(ctx context.Context, db *gorm.DB, txnID, reviewerID int64, note string) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bt, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if bt.Status != StatusPending && bt.Status != StatusProcessing {
			return ErrNotPending
		}
		userID = bt.UserID
		u, err := lockUserRow(tx, bt.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			return ErrTxnNotFound
		}

		now := time.Now()
		updates := map[string]any{
			"status": StatusCompleted, "reviewed_by": reviewerID, "reviewed_at": now, "settled_at": now,
		}
		if strings.TrimSpace(note) != "" {
			updates["review_note"] = note
		}

		var newBalance, newHeld float64
		switch bt.Kind {
		case TxnDeposit:
			// The account keeps the amount minus its charge.
			newBalance, newHeld = round2(u.Balance+round2(bt.Amount-bt.ChargeAmount)), round2(u.Held)
			if err := setBalance(tx, bt.UserID, newBalance, nil); err != nil {
				return err
			}
			updates["balance_before"] = round2(u.Balance)
		case TxnWithdrawal:
			// The money left the balance at submit time; just drop the hold.
			totalHold := round2(bt.Amount + bt.ChargeAmount)
			newBalance, newHeld = round2(u.Balance), round2(u.Held-totalHold)
			if err := setBalance(tx, bt.UserID, newBalance, &newHeld); err != nil {
				return err
			}
		default:
			return ErrNotPending
		}
		updates["balance_after"], updates["held_after"] = newBalance, newHeld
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
			partnerMargin, err := creditPartnerCommissionMargin(ctx, tx, bt, reviewerID)
			if err != nil {
				return err
			}
			if partnerMargin > 0 {
				if err := tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).
					Update("admin_profit", round2(bt.ChargeAmount-bt.CommissionAmount-partnerMargin)).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	return finish(ctx, db, userID, txnID, false, err)
}

// RejectTransaction turns a pending request down, releasing any hold. The
// reason is stored in review_note so the requester's own note survives.
func RejectTransaction(ctx context.Context, db *gorm.DB, txnID, reviewerID int64, reason string) (*User, *TransactionView, error) {
	var userID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bt, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if bt.Status != StatusPending && bt.Status != StatusProcessing {
			return ErrNotPending
		}
		userID = bt.UserID
		u, err := lockUserRow(tx, bt.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			return ErrTxnNotFound
		}
		newBalance, newHeld := round2(u.Balance), round2(u.Held)
		if bt.Kind == TxnWithdrawal {
			if newBalance, newHeld, err = releaseHold(tx, u, bt); err != nil {
				return err
			}
		}
		now := time.Now()
		return tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).Updates(map[string]any{
			"status": StatusFailed, "balance_after": newBalance, "held_after": newHeld,
			"review_note": reason, "reviewed_by": reviewerID, "reviewed_at": now, "settled_at": now,
		}).Error
	})
	return finish(ctx, db, userID, txnID, false, err)
}

// ReverseTransaction undoes a completed row by writing a compensating entry;
// the original is marked reversed and stays in the ledger.
func ReverseTransaction(ctx context.Context, db *gorm.DB, txnID, actorID int64, note string) (*User, *TransactionView, error) {
	var userID, newID int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		orig, err := lockTxn(tx, txnID)
		if err != nil {
			return err
		}
		if orig.Status != StatusCompleted || orig.Kind == TxnReversal || orig.MirrorOf != nil {
			return ErrNotReversible
		}
		userID = orig.UserID
		u, err := lockUserRow(tx, orig.UserID)
		if err != nil {
			return err
		}
		if u == nil {
			return ErrTxnNotFound
		}
		// delta is what the original row put into the account; undoing takes it back.
		delta := round2(orig.Amount - orig.ChargeAmount)
		revDir := "debit"
		if orig.Type == "debit" {
			delta = -round2(orig.Amount + orig.ChargeAmount)
			revDir = "credit"
		}
		newBalance := round2(u.Balance - delta)
		if newBalance < -u.CreditLimit {
			return ErrOverCreditLimit
		}
		if err := setBalance(tx, orig.UserID, newBalance, nil); err != nil {
			return err
		}
		if err := tx.Model(&BalanceTransaction{}).Where("id = ?", txnID).
			Update("status", StatusReversed).Error; err != nil {
			return err
		}
		now := time.Now()
		rev := &BalanceTransaction{
			UserID: orig.UserID, Kind: TxnReversal, Type: revDir, Status: StatusCompleted,
			Method: "manual", Amount: round2(absf(delta)), BalanceBefore: round2(u.Balance), BalanceAfter: newBalance, HeldAfter: round2(u.Held),
			Note: orDefault(note, "reversal"), ReversalOf: &txnID, CounterpartyID: orig.CounterpartyID,
			RequestedBy: &actorID, CreatedBy: &actorID, ReviewedBy: &actorID,
			ReviewedAt: &now, SettledAt: &now,
		}
		if err := createTxn(tx, rev); err != nil {
			return err
		}
		newID = rev.ID

		// A transfer has two legs; reversing one must give the other side its money back.
		if orig.Kind == TxnTransfer && orig.LinkedID != nil {
			other, err := lockTxn(tx, *orig.LinkedID)
			if err != nil {
				return err
			}
			if other.Status == StatusCompleted {
				ou, err := lockUserRow(tx, other.UserID)
				if err != nil {
					return err
				}
				if ou == nil {
					return ErrTxnNotFound
				}
				otherDelta := round2(other.Amount)
				otherDir := "debit"
				if other.Type == "debit" {
					otherDelta, otherDir = -otherDelta, "credit"
				}
				otherBalance := round2(ou.Balance - otherDelta)
				if otherBalance < -ou.CreditLimit {
					return ErrOverCreditLimit
				}
				if err := setBalance(tx, other.UserID, otherBalance, nil); err != nil {
					return err
				}
				if err := tx.Model(&BalanceTransaction{}).Where("id = ?", other.ID).
					Update("status", StatusReversed).Error; err != nil {
					return err
				}
				leg := &BalanceTransaction{
					UserID: other.UserID, Kind: TxnReversal, Type: otherDir, Status: StatusCompleted,
					Method: "internal", Amount: round2(absf(otherDelta)),
					BalanceBefore: round2(ou.Balance), BalanceAfter: otherBalance, HeldAfter: round2(ou.Held),
					Note: orDefault(note, "reversal"), ReversalOf: &other.ID, LinkedID: &rev.ID,
					CounterpartyID: other.CounterpartyID,
					RequestedBy:    &actorID, CreatedBy: &actorID, ReviewedBy: &actorID,
					ReviewedAt: &now, SettledAt: &now,
				}
				if err := createTxn(tx, leg); err != nil {
					return err
				}
				if err := tx.Model(&BalanceTransaction{}).Where("id = ?", rev.ID).
					Update("linked_id", leg.ID).Error; err != nil {
					return err
				}
			}
		}

		// Reverse the counterparty mirror too.
		if orig.Kind != TxnTransfer && orig.CounterpartyID != nil {
			origMirror := round2(-orig.Amount + orig.CommissionAmount)
			if orig.Kind == TxnWithdrawal {
				origMirror = round2(orig.Amount + orig.CommissionAmount)
			}
			if err := postMirrors(tx, *orig.CounterpartyID, -origMirror, TxnReversal, rev.ID, orig.UserID, actorID, orig.MFSNumber, orig.MFSProvider, orig.MFSType); err != nil {
				return err
			}
			if err := reversePartnerCommissionMargin(tx, orig.ID, rev.ID, actorID); err != nil {
				return err
			}
		}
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

// GetTransactionRow returns the raw ledger row, for permission checks.
func GetTransactionRow(ctx context.Context, db *gorm.DB, id int64) (*BalanceTransaction, error) {
	var bt BalanceTransaction
	err := db.WithContext(ctx).First(&bt, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrTxnNotFound
	}
	if err != nil {
		return nil, err
	}
	return &bt, nil
}

// TxnFilter narrows the ledger listing.
type TxnFilter struct {
	UserID    *int64   // rows on this one account
	OwnerIDs  []int64  // visibility: rows belonging to any of these accounts
	Statuses  []string // any of these statuses
	Kinds     []string // any of these kinds
	CreatedBy *int64
	Search    string // reference, note, MFS number or account name
	From      *time.Time
	To        *time.Time

	// DraftsOf limits draft rows to the ones this user created; every other
	// status stays visible. Nil shows all drafts (reviewers only).
	DraftsOf *int64

	Limit  int
	Offset int
}

func (f TxnFilter) apply(q *gorm.DB) *gorm.DB {
	if f.UserID != nil {
		q = q.Where("t.user_id = ?", *f.UserID)
	}
	if len(f.OwnerIDs) > 0 {
		q = q.Where("t.user_id IN ?", f.OwnerIDs)
	}
	if f.DraftsOf != nil {
		q = q.Where("t.status <> ? OR t.created_by = ?", StatusDraft, *f.DraftsOf)
	}
	if len(f.Statuses) > 0 {
		q = q.Where("t.status IN ?", f.Statuses)
	}
	if len(f.Kinds) > 0 {
		q = q.Where("t.kind IN ?", f.Kinds)
	}
	if f.CreatedBy != nil {
		q = q.Where("t.created_by = ?", *f.CreatedBy)
	}
	if s := strings.TrimSpace(f.Search); s != "" {
		like := "%" + s + "%"
		q = q.Where(
			`t.reference ILIKE ? OR t.mfs_number ILIKE ? OR t.upstream_trxid ILIKE ? OR t.note ILIKE ? OR u.name ILIKE ? OR EXISTS (SELECT 1 FROM payment_sessions ps WHERE ps.transaction_id = t.id AND (UPPER(ps.trx_id) = UPPER(?) OR ps.trx_id ILIKE ?))`,
			like, like, like, like, like, s, like,
		)
	}
	if f.From != nil {
		q = q.Where("t.created_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("t.created_at <= ?", *f.To)
	}
	return q
}

// ListTransactions returns a page of ledger rows plus the total that matched.
// ListTransactions returns one page of ledger rows. It no longer counts the
// whole filtered set: the count comes with the totals (see CachedTxnTotals),
// so a page costs one aggregate scan instead of two.
func ListTransactions(ctx context.Context, db *gorm.DB, f TxnFilter) ([]TransactionView, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	out := []TransactionView{}
	if err := f.apply(viewQuery(ctx, db)).
		Order("t.id DESC").Limit(f.Limit).Offset(f.Offset).
		Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

func FindTransactionViewByID(ctx context.Context, db *gorm.DB, id int64) (*TransactionView, error) {
	var out TransactionView
	res := viewQuery(ctx, db).Where("t.id = ?", id).Limit(1).Scan(&out)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return &out, nil
}

// cacheKey identifies a filter's matching set (paging excluded).
func (f TxnFilter) cacheKey() string {
	p := func(v *int64) string {
		if v == nil {
			return "-"
		}
		return strconv.FormatInt(*v, 10)
	}
	t := func(v *time.Time) string {
		if v == nil {
			return "-"
		}
		return strconv.FormatInt(v.UnixNano(), 10)
	}
	return fmt.Sprintf("u=%s|o=%v|s=%v|k=%v|c=%s|q=%s|f=%s|t=%s|d=%s",
		p(f.UserID), f.OwnerIDs, f.Statuses, f.Kinds, p(f.CreatedBy), f.Search, t(f.From), t(f.To), p(f.DraftsOf))
}

// TxnTotalsTTL is how long ledger totals (and the row count) may be reused.
// Totals are a full scan of the matching rows; on a busy dashboard many
// requests hit the same filter every second, so they share one scan.
const TxnTotalsTTL = 3 * time.Second

type totalsEntry struct {
	mu  sync.Mutex
	at  time.Time
	val *TxnTotals
}

var (
	totalsMu    sync.Mutex
	totalsCache = map[string]*totalsEntry{}
)

// CachedTxnTotals returns SumTransactions for the filter, computing it at most
// once per TxnTotalsTTL per filter even under many concurrent requests.
func CachedTxnTotals(ctx context.Context, db *gorm.DB, f TxnFilter) (*TxnTotals, error) {
	key := f.cacheKey()
	totalsMu.Lock()
	e, ok := totalsCache[key]
	if !ok {
		if len(totalsCache) > 2000 {
			totalsCache = map[string]*totalsEntry{}
		}
		e = &totalsEntry{}
		totalsCache[key] = e
	}
	totalsMu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.val != nil && time.Since(e.at) < TxnTotalsTTL {
		v := *e.val
		return &v, nil
	}
	v, err := SumTransactions(ctx, db, f)
	if err != nil {
		return nil, err
	}
	e.val, e.at = v, time.Now()
	out := *v
	return &out, nil
}

// TxnTotals summarises a filtered slice of the ledger.
type TxnTotals struct {
	Count          int64   `json:"count"`
	CreditAmount   float64 `json:"credit_amount"`
	DebitAmount    float64 `json:"debit_amount"`
	ChargeTotal    float64 `json:"charge_total"`
	CommissionPaid float64 `json:"commission_total"`
	AdminProfit    float64 `json:"admin_profit"`
}

// SumTransactions totals the rows a filter matches.
func SumTransactions(ctx context.Context, db *gorm.DB, f TxnFilter) (*TxnTotals, error) {
	var t TxnTotals
	q := f.apply(db.WithContext(ctx).
		Table("balance_transactions AS t").
		Joins("JOIN users u ON u.id = t.user_id"))
	err := q.Select(`
		COUNT(*) AS count,
		COALESCE(SUM(CASE WHEN t.type = 'credit' THEN t.amount ELSE 0 END), 0)::float8 AS credit_amount,
		COALESCE(SUM(CASE WHEN t.type = 'debit' THEN t.amount ELSE 0 END), 0)::float8 AS debit_amount,
		COALESCE(SUM(t.charge_amount), 0)::float8 AS charge_total,
		COALESCE(SUM(t.commission_amount), 0)::float8 AS commission_paid,
		COALESCE(SUM(t.admin_profit), 0)::float8 AS admin_profit`).
		Scan(&t).Error
	if err != nil {
		return nil, err
	}
	return &t, nil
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
