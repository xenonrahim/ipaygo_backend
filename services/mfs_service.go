package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"backend/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type MFSService struct {
	DB *gorm.DB
}

type MFSLookupResult struct {
	Number      string `json:"number"`
	Provider    string `json:"provider"`
	AccountType string `json:"account_type"`
	OwnerID     int64  `json:"owner_id"`
	OwnerName   string `json:"owner_name"`
	OwnerRole   string `json:"owner_role"`
}

func requireKYCVerified(actor *models.User) error {
	if actor != nil && actor.Role != models.RoleAdmin && actor.KYCStatus != models.KYCVerified {
		return NewError(http.StatusForbidden, "your account KYC is not verified yet — waiting for admin approval")
	}
	return nil
}

func canManageMFSFor(actor *models.User, perms []string, targetID int64) bool {
	if actor != nil && actor.ID == targetID {
		return true
	}
	for _, p := range perms {
		if p == "balance:manage" || p == "users:update" || p == "agents:manage" {
			return true
		}
	}
	return false
}

func (s *MFSService) ListProviders(ctx context.Context) ([]models.MFSProviderSetting, error) {
	rows, err := models.ListMFSProviders(ctx, s.DB)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load MFS providers", err)
	}
	return rows, nil
}

func (s *MFSService) UpsertProvider(ctx context.Context, code, name, logoURL string, isActive, personalEnabled, merchantEnabled, agentEnabled bool, minAmount, maxAmount, dailyLimit float64, ch models.MFSChannelLimits) (*models.MFSProviderSetting, error) {
	row, err := models.UpsertMFSProvider(ctx, s.DB, code, name, logoURL, isActive, personalEnabled, merchantEnabled, agentEnabled, minAmount, maxAmount, dailyLimit, ch)
	if errors.Is(err, models.ErrInvalidMFS) {
		return nil, NewError(http.StatusBadRequest, "provider code and name are required")
	}
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to save MFS provider", err)
	}
	return row, nil
}

func (s *MFSService) ListAll(ctx context.Context, actor *models.User, provider string) ([]models.MFSAccount, error) {
	var partnerID *int64
	if actor != nil && actor.Role == models.RolePartner {
		pid := actor.ID
		partnerID = &pid
	}
	accounts, err := models.ListAllMFSAccounts(ctx, s.DB, provider, partnerID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load MFS numbers", err)
	}
	return accounts, nil
}

func (s *MFSService) List(ctx context.Context, actor *models.User, perms []string, targetID int64) ([]models.MFSAccount, error) {
	if !canManageMFSFor(actor, perms, targetID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	accounts, err := models.ListMFSAccounts(ctx, s.DB, targetID)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to load cash points", err)
	}
	return accounts, nil
}

func (s *MFSService) Add(ctx context.Context, actor *models.User, perms []string, targetID int64, provider, accountType, number, label string, minAmount, maxAmount, dailyLimit *float64) (*models.MFSAccount, error) {
	if err := requireKYCVerified(actor); err != nil {
		return nil, err
	}
	if !canManageMFSFor(actor, perms, targetID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	autoApprove := actor != nil && actor.Role == models.RoleAdmin
	acc, err := models.CreateMFSAccount(ctx, s.DB, targetID, provider, accountType, number, label, autoApprove, minAmount, maxAmount, dailyLimit)
	switch {
	case errors.Is(err, models.ErrInvalidMFS):
		return nil, NewError(http.StatusBadRequest, "provider (bkash/nagad/rocket), type (personal/merchant/agent) and number are required")
	case errors.Is(err, models.ErrMFSOwnerRole):
		return nil, NewError(http.StatusUnprocessableEntity, "only agents and partners can hold MFS numbers")
	case errors.Is(err, models.ErrDuplicateMFS):
		return nil, NewError(http.StatusConflict, "this MFS number is already registered for this provider and account type")
	case errors.Is(err, models.ErrMFSNotFound):
		return nil, NewError(http.StatusNotFound, "user not found")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "failed to add cash point", err)
	default:
		return acc, nil
	}
}

func (s *MFSService) loadMFS(ctx context.Context, id int64) (*models.MFSAccount, error) {
	var acc models.MFSAccount
	if err := s.DB.WithContext(ctx).First(&acc, id).Error; err != nil {
		return nil, err
	}
	return &acc, nil
}

func (s *MFSService) Toggle(ctx context.Context, actor *models.User, perms []string, id int64, active bool, status string) (*models.MFSAccount, error) {
	if err := requireKYCVerified(actor); err != nil {
		return nil, err
	}
	existing, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, existing.UserID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}

	isAdmin := actor != nil && actor.Role == models.RoleAdmin
	if !isAdmin && existing.Status != "" && existing.Status != models.MFSStatusApproved {
		return nil, NewError(http.StatusForbidden, "this number is waiting for admin approval")
	}

	nextStatus := ""
	if isAdmin {
		switch status {
		case models.MFSStatusApproved:
			nextStatus = models.MFSStatusApproved
			active = true
		case models.MFSStatusRejected:
			nextStatus = models.MFSStatusRejected
			active = false
		default:
			if active && existing.Status != models.MFSStatusApproved {
				nextStatus = models.MFSStatusApproved
			}
		}
	}

	acc, err := models.SetMFSStatus(ctx, s.DB, id, active, nextStatus)
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update cash point", err)
	}
	return acc, nil
}

func (s *MFSService) UpdateLimits(ctx context.Context, actor *models.User, perms []string, id int64, minAmount, maxAmount, dailyLimit float64) (*models.MFSAccount, error) {
	if err := requireKYCVerified(actor); err != nil {
		return nil, err
	}
	existing, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, existing.UserID) {
		return nil, NewError(http.StatusForbidden, "not allowed")
	}
	acc, err := models.UpdateMFSLimits(ctx, s.DB, id, minAmount, maxAmount, dailyLimit)
	if errors.Is(err, models.ErrInvalidMFS) {
		return nil, NewError(http.StatusBadRequest, "invalid limits (min >= 0, max > 0, daily > 0)")
	}
	if err != nil {
		return nil, WrapError(http.StatusInternalServerError, "failed to update limits", err)
	}
	return acc, nil
}

func (s *MFSService) Delete(ctx context.Context, actor *models.User, perms []string, id int64) error {
	if err := requireKYCVerified(actor); err != nil {
		return err
	}
	existing, err := s.loadMFS(ctx, id)
	if err != nil {
		return NewError(http.StatusNotFound, "cash point not found")
	}
	if !canManageMFSFor(actor, perms, existing.UserID) {
		return NewError(http.StatusForbidden, "not allowed")
	}
	if err := models.DeleteMFSAccount(ctx, s.DB, id); err != nil {
		return WrapError(http.StatusInternalServerError, "failed to remove cash point", err)
	}
	return nil
}

func (s *MFSService) Lookup(ctx context.Context, number string) (*MFSLookupResult, error) {
	if number == "" {
		return nil, NewError(http.StatusBadRequest, "number is required")
	}
	acc, owner, err := models.FindMFSByNumber(ctx, s.DB, number)
	switch {
	case errors.Is(err, models.ErrMFSNotFound):
		return nil, NewError(http.StatusNotFound, "number not registered")
	case errors.Is(err, models.ErrMFSInactive):
		return nil, NewError(http.StatusUnprocessableEntity, "number is inactive")
	case err != nil:
		return nil, WrapError(http.StatusInternalServerError, "lookup failed", err)
	default:
		return &MFSLookupResult{
			Number:      acc.Number,
			Provider:    acc.Provider,
			AccountType: acc.AccountType,
			OwnerID:     owner.ID,
			OwnerName:   owner.Name,
			OwnerRole:   owner.Role,
		}, nil
	}
}

type MFSBalanceResult struct {
	Success   bool    `json:"success"`
	Balance   float64 `json:"balance"`
	Bank      string  `json:"bank"`
	MemberID  string  `json:"member_id"`
	SimNumber string  `json:"sim_number"`
	SimType   string  `json:"sim_type"`
	Ready     bool    `json:"ready"`
	Time      string  `json:"time"`
}

func canCheckMFSBalance(actor *models.User, perms []string, owner *models.User) bool {
	if canManageMFSFor(actor, perms, owner.ID) {
		return true
	}
	if actor != nil && owner.PartnerID != nil && *owner.PartnerID == actor.ID {
		return true
	}
	for _, p := range perms {
		if p == "users:read" || p == "agents:read" || p == "roles:manage" {
			return true
		}
	}
	return false
}

// FlexUnixTime unmarshals Unix timestamps from int, float (e.g. 1797437087.393),
// numeric string, or common date-time strings, normalizing milliseconds to seconds.
type FlexUnixTime int64

func (t *FlexUnixTime) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*t = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		s = strings.Trim(s, `"`)
		if s == "" {
			*t = 0
			return nil
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
			if dt, err := time.Parse(layout, s); err == nil {
				*t = FlexUnixTime(dt.Unix())
				return nil
			}
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*t = 0
		return nil
	}
	sec := int64(f)
	if sec > 1_000_000_000_000 {
		sec /= 1000
	}
	*t = FlexUnixTime(sec)
	return nil
}

type MFSHistoryItem struct {
	ID           int64        `json:"id"`
	Operator     string       `json:"operator"`
	AccountType  string       `json:"account_type"`
	MSISDN       string       `json:"msisdn"`
	TxnID        string       `json:"txn_id"`
	Direction    string       `json:"direction"`
	TxnType      string       `json:"txn_type"`
	Amount       float64      `json:"amount"`
	Fee          float64      `json:"fee"`
	Counterparty string       `json:"counterparty"`
	BalanceAfter float64      `json:"balance_after"`
	Source       string       `json:"source"`
	CreatedAt    FlexUnixTime `json:"created_at"`
}

type MFSHistoryResult struct {
	Success   bool             `json:"success"`
	Bank      string           `json:"bank"`
	Count     int              `json:"count"`
	History   []MFSHistoryItem `json:"history"`
	Txn       *MFSHistoryItem  `json:"txn,omitempty"`
	MemberID  string           `json:"member_id"`
	SimNumber string           `json:"sim_number"`
	SimType   string           `json:"sim_type"`
}

type MFSStatusResult struct {
	Success   bool   `json:"success"`
	Active    bool   `json:"active"`
	Ready     bool   `json:"ready"`
	Service   string `json:"service"`
	Bank      string `json:"bank"`
	MemberID  string `json:"member_id"`
	SimNumber string `json:"sim_number"`
	SimType   string `json:"sim_type"`
	Time      string `json:"time"`
}

type MFSTransferRequest struct {
	OrderID   string  `json:"order_id"`
	Amount    float64 `json:"amount"`
	Receiver  string  `json:"receiver"`
	Reference string  `json:"reference"`
}

type MFSCashOutRequest struct {
	Amount   float64 `json:"amount"`
	Receiver string  `json:"receiver"`
}

type MFSTransferResult struct {
	Success    bool    `json:"success"`
	Bank       string  `json:"bank"`
	SimType    string  `json:"sim_type"`
	SimNumber  string  `json:"sim_number"`
	Receiver   string  `json:"receiver"`
	Amount     float64 `json:"amount"`
	TrxID      string  `json:"trxid"`
	Balance    float64 `json:"balance"`
	Time       string  `json:"time"`
	Fee        float64 `json:"fee"`
	Commission float64 `json:"commission"`
	OrderID    string  `json:"order_id"`
}

func (s *MFSService) prepareUpstreamMFSRequestByID(
	ctx context.Context,
	id int64,
	method string,
	pathWithQuery string,
	body io.Reader,
) (*models.MFSAccount, *models.Aggregator, *http.Request, string, error) {
	acc, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, nil, nil, "", NewError(http.StatusNotFound, "cash point not found")
	}
	owner, err := models.FindUserByID(ctx, s.DB, acc.UserID)
	if err != nil {
		return nil, nil, nil, "", NewError(http.StatusNotFound, "owner not found")
	}

	agg, err := FindAggregatorForProvider(ctx, s.DB, acc.Provider)
	if err != nil {
		return nil, nil, nil, "", WrapError(http.StatusInternalServerError, "failed to load upstream aggregator", err)
	}
	if agg == nil {
		return nil, nil, nil, "", NewError(http.StatusUnprocessableEntity, fmt.Sprintf("no active upstream aggregator supports %s", acc.Provider))
	}

	memberID := strings.TrimSpace(owner.UpstreamMemberID)
	accessKey := strings.TrimSpace(owner.UpstreamAccessKey)
	publicKey := strings.TrimSpace(owner.UpstreamPublicKey)
	if memberID == "" || accessKey == "" || publicKey == "" {
		memberID = strings.TrimSpace(agg.MemberID)
		accessKey = strings.TrimSpace(agg.APISecret)
		publicKey = strings.TrimSpace(agg.APIKey)
	}
	if memberID == "" || accessKey == "" || publicKey == "" {
		return nil, nil, nil, "", NewError(http.StatusUnprocessableEntity, "upstream credentials are not configured")
	}

	simType := "personal"
	if strings.EqualFold(acc.AccountType, models.MFSTypeAgent) {
		simType = "agent"
	} else if strings.EqualFold(acc.AccountType, models.MFSTypeMerchant) {
		simType = "merchant"
	}

	endpoint := strings.TrimRight(agg.BaseURL, "/") + pathWithQuery
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, nil, nil, "", NewError(http.StatusBadRequest, "invalid upstream url: "+err.Error())
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("member-id", memberID)
	req.Header.Set("access-key", accessKey)
	req.Header.Set("public-key", publicKey)
	req.Header.Set("bank", strings.ToLower(strings.TrimSpace(acc.Provider)))
	req.Header.Set("sim-type", simType)
	req.Header.Set("sim-number", strings.TrimSpace(acc.Number))
	return acc, agg, req, endpoint, nil
}

func (s *MFSService) prepareUpstreamMFSRequest(
	ctx context.Context,
	actor *models.User,
	perms []string,
	id int64,
	method string,
	pathWithQuery string,
	body io.Reader,
) (*models.Aggregator, *http.Request, string, error) {
	if err := requireKYCVerified(actor); err != nil {
		return nil, nil, "", err
	}
	acc, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, nil, "", NewError(http.StatusNotFound, "cash point not found")
	}
	owner, err := models.FindUserByID(ctx, s.DB, acc.UserID)
	if err != nil {
		return nil, nil, "", NewError(http.StatusNotFound, "owner not found")
	}
	if !canCheckMFSBalance(actor, perms, owner) {
		return nil, nil, "", NewError(http.StatusForbidden, "not allowed")
	}
	_, agg, req, endpoint, err := s.prepareUpstreamMFSRequestByID(ctx, id, method, pathWithQuery, body)
	return agg, req, endpoint, err
}

// CheckBalance queries the upstream aggregator's /api/gateway/balance endpoint for a registered MFS number.
func (s *MFSService) CheckBalance(ctx context.Context, actor *models.User, perms []string, id int64) (*MFSBalanceResult, error) {
	agg, req, endpoint, err := s.prepareUpstreamMFSRequest(ctx, actor, perms, id, http.MethodGet, "/api/gateway/balance", nil)
	if err != nil {
		return nil, err
	}
	res, err := s.doUpstreamBalanceGet(ctx, agg, req, endpoint)
	if err == nil && res != nil {
		SetCachedSIMBalance(id, res.Balance)
	}
	return res, err
}

func (s *MFSService) checkUpstreamBalanceByID(ctx context.Context, id int64) (*MFSBalanceResult, error) {
	_, agg, req, endpoint, err := s.prepareUpstreamMFSRequestByID(ctx, id, http.MethodGet, "/api/gateway/balance", nil)
	if err != nil {
		return nil, err
	}
	return s.doUpstreamBalanceGet(ctx, agg, req, endpoint)
}

func (s *MFSService) doUpstreamBalanceGet(ctx context.Context, agg *models.Aggregator, req *http.Request, endpoint string) (*MFSBalanceResult, error) {

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_balance", http.MethodGet, endpoint, 0, err.Error(), req.Header, "", "")
		return nil, NewError(http.StatusBadGateway, "upstream request failed: "+err.Error())
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		MFSBalanceResult
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_balance", http.MethodGet, endpoint, resp.StatusCode, "non-JSON response", req.Header, "", string(raw))
		return nil, NewError(http.StatusBadGateway, fmt.Sprintf("upstream returned non-JSON (HTTP %d)", resp.StatusCode))
	}
	if resp.StatusCode >= 400 || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected balance check (HTTP %d)", resp.StatusCode)
		}
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_balance", http.MethodGet, endpoint, resp.StatusCode, msg, req.Header, "", string(raw))
		status := http.StatusBadGateway
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = http.StatusUnprocessableEntity
		}
		return nil, NewError(status, msg)
	}

	RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_balance", http.MethodGet, endpoint, resp.StatusCode, "", req.Header, "", string(raw))
	return &parsed.MFSBalanceResult, nil
}

// GetHistory queries the upstream aggregator's /api/gateway/history endpoint for a registered MFS number.
func (s *MFSService) GetHistory(ctx context.Context, actor *models.User, perms []string, id int64, limit int, trxid string) (*MFSHistoryResult, error) {
	if limit <= 0 {
		limit = 20
	} else if limit > 200 {
		limit = 200
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	if strings.TrimSpace(trxid) != "" {
		q.Set("trxid", strings.TrimSpace(trxid))
	}
	agg, req, endpoint, err := s.prepareUpstreamMFSRequest(ctx, actor, perms, id, http.MethodGet, "/api/gateway/history?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	return s.doUpstreamHistoryGet(ctx, id, agg, req, endpoint)
}

// ErrUpstreamRateLimited is returned when the upstream MFS provider is in a rate-limit cooldown.
var ErrUpstreamRateLimited = NewError(http.StatusTooManyRequests, "upstream rate limited; cooling down (try again in 2 minutes)")

var (
	historyLimiterMu        sync.Mutex
	historyRateLimitUntil   = map[int64]time.Time{}
	historyRateLimitStrikes = map[int64]int{}
	historyLastCallAt       = map[int64]time.Time{}
	historySweepLastAt      = map[string]time.Time{}
)

func isHistoryRateLimited(mfsAccountID int64) bool {
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	until, ok := historyRateLimitUntil[mfsAccountID]
	return ok && time.Now().Before(until)
}

func setHistoryRateLimited(mfsAccountID int64, d time.Duration) {
	if mfsAccountID <= 0 {
		return
	}
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	historyRateLimitUntil[mfsAccountID] = time.Now().Add(d)
}

func setHistoryRateLimitedWithBackoff(mfsAccountID int64) {
	if mfsAccountID <= 0 {
		return
	}
	backoffs := []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	strikes := historyRateLimitStrikes[mfsAccountID]
	idx := strikes
	if idx >= len(backoffs) {
		idx = len(backoffs) - 1
	}
	historyRateLimitStrikes[mfsAccountID] = strikes + 1
	historyRateLimitUntil[mfsAccountID] = time.Now().Add(backoffs[idx])
}

func resetHistoryRateLimit(mfsAccountID int64) {
	if mfsAccountID <= 0 {
		return
	}
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	delete(historyRateLimitStrikes, mfsAccountID)
	delete(historyRateLimitUntil, mfsAccountID)
}

func recordHistoryCall(mfsAccountID int64) {
	if mfsAccountID <= 0 {
		return
	}
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	historyLastCallAt[mfsAccountID] = time.Now()
}

// CanCallHistoryUpstream returns true if mfsAccountID is not rate-limited and
// at least minSpacing has elapsed since the last /api/gateway/history call for it.
func CanCallHistoryUpstream(mfsAccountID int64, minSpacing time.Duration) bool {
	if mfsAccountID <= 0 {
		return false
	}
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	if until, ok := historyRateLimitUntil[mfsAccountID]; ok && time.Now().Before(until) {
		return false
	}
	if last, ok := historyLastCallAt[mfsAccountID]; ok && time.Since(last) < minSpacing {
		return false
	}
	return true
}

// ShouldPollHistoryUpstream enforces a per-session cooldown for background sweeper
// upstream calls so we do not trigger provider rate limits (e.g. TOO_MANY_API_CALLS).
func (s *MFSService) ShouldPollHistoryUpstream(mfsAccountID int64, trxID string, cooldown time.Duration) bool {
	if mfsAccountID <= 0 {
		return false
	}
	key := fmt.Sprintf("%d:%s", mfsAccountID, strings.ToUpper(strings.TrimSpace(trxID)))
	historyLimiterMu.Lock()
	defer historyLimiterMu.Unlock()
	if until, ok := historyRateLimitUntil[mfsAccountID]; ok && time.Now().Before(until) {
		return false
	}
	if last, ok := historySweepLastAt[key]; ok && time.Since(last) < cooldown {
		return false
	}
	historySweepLastAt[key] = time.Now()
	return true
}

func (s *MFSService) GetHistoryByID(ctx context.Context, id int64, limit int, trxid string) (*MFSHistoryResult, error) {
	if isHistoryRateLimited(id) {
		return nil, ErrUpstreamRateLimited
	}
	if limit <= 0 {
		limit = 20
	} else if limit > 200 {
		limit = 200
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	if strings.TrimSpace(trxid) != "" {
		q.Set("trxid", strings.TrimSpace(trxid))
	}
	_, agg, req, endpoint, err := s.prepareUpstreamMFSRequestByID(ctx, id, http.MethodGet, "/api/gateway/history?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	return s.doUpstreamHistoryGet(ctx, id, agg, req, endpoint)
}

func (s *MFSService) doUpstreamHistoryGet(ctx context.Context, mfsAccountID int64, agg *models.Aggregator, req *http.Request, endpoint string) (*MFSHistoryResult, error) {
	recordHistoryCall(mfsAccountID)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_history", http.MethodGet, endpoint, 0, err.Error(), req.Header, "", "")
		return nil, NewError(http.StatusBadGateway, "upstream request failed: "+err.Error())
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var parsed struct {
		MFSHistoryResult
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_history", http.MethodGet, endpoint, resp.StatusCode, "JSON parse error: "+err.Error(), req.Header, "", string(raw))
		return nil, NewError(http.StatusBadGateway, fmt.Sprintf("upstream returned non-JSON (HTTP %d)", resp.StatusCode))
	}
	hasData := len(parsed.History) > 0 || (parsed.Txn != nil && strings.TrimSpace(parsed.Txn.TxnID) != "")
	if resp.StatusCode >= 400 || strings.TrimSpace(parsed.Error) != "" || (!parsed.Success && !hasData) {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected history check (HTTP %d)", resp.StatusCode)
		}
		if strings.Contains(strings.ToUpper(msg), "TOO_MANY_API_CALLS") || strings.Contains(strings.ToLower(msg), "rate limit") {
			setHistoryRateLimitedWithBackoff(mfsAccountID)
		} else if resp.StatusCode == http.StatusNotFound {
			setHistoryRateLimited(mfsAccountID, 30*time.Minute)
		}
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_history", http.MethodGet, endpoint, resp.StatusCode, msg, req.Header, "", string(raw))
		status := http.StatusBadGateway
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = http.StatusUnprocessableEntity
		}
		return nil, NewError(status, msg)
	}
	parsed.Success = true
	resetHistoryRateLimit(mfsAccountID)

	if parsed.Txn != nil && strings.TrimSpace(parsed.Txn.TxnID) != "" && len(parsed.History) == 0 {
		parsed.History = []MFSHistoryItem{*parsed.Txn}
		if parsed.Count == 0 {
			parsed.Count = 1
		}
	}

	RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_history", http.MethodGet, endpoint, resp.StatusCode, "", req.Header, "", string(raw))
	s.saveHistoryEntries(ctx, mfsAccountID, agg.Code, &parsed.MFSHistoryResult)
	return &parsed.MFSHistoryResult, nil
}

func (s *MFSService) executeUpstreamMFSPost(
	ctx context.Context,
	actor *models.User,
	perms []string,
	id int64,
	action string,
	path string,
	payload any,
) (*MFSTransferResult, error) {
	bodyBytes, _ := json.Marshal(payload)
	agg, req, endpoint, err := s.prepareUpstreamMFSRequest(
		ctx,
		actor,
		perms,
		id,
		http.MethodPost,
		path,
		bytes.NewReader(bodyBytes),
	)
	if err != nil {
		return nil, err
	}
	return s.doUpstreamMFSPost(ctx, agg, req, endpoint, action, bodyBytes)
}

func (s *MFSService) executeUpstreamMFSPostByID(
	ctx context.Context,
	id int64,
	action string,
	path string,
	payload any,
) (*MFSTransferResult, error) {
	bodyBytes, _ := json.Marshal(payload)
	_, agg, req, endpoint, err := s.prepareUpstreamMFSRequestByID(
		ctx,
		id,
		http.MethodPost,
		path,
		bytes.NewReader(bodyBytes),
	)
	if err != nil {
		return nil, err
	}
	return s.doUpstreamMFSPost(ctx, agg, req, endpoint, action, bodyBytes)
}

func (s *MFSService) doUpstreamMFSPost(
	ctx context.Context,
	agg *models.Aggregator,
	req *http.Request,
	endpoint string,
	action string,
	bodyBytes []byte,
) (*MFSTransferResult, error) {

	client := &http.Client{Timeout: 25 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, action, http.MethodPost, endpoint, 0, err.Error(), req.Header, string(bodyBytes), "")
		return nil, NewError(http.StatusBadGateway, "upstream request failed: "+err.Error())
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		MFSTransferResult
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, action, http.MethodPost, endpoint, resp.StatusCode, "non-JSON response", req.Header, string(bodyBytes), string(raw))
		return nil, NewError(http.StatusBadGateway, fmt.Sprintf("upstream returned non-JSON (HTTP %d)", resp.StatusCode))
	}
	if resp.StatusCode >= 400 || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected %s (HTTP %d)", action, resp.StatusCode)
		}
		RecordUpstreamLog(ctx, s.DB, agg.Code, action, http.MethodPost, endpoint, resp.StatusCode, msg, req.Header, string(bodyBytes), string(raw))
		status := http.StatusBadGateway
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = http.StatusUnprocessableEntity
		}
		return nil, NewError(status, msg)
	}

	RecordUpstreamLog(ctx, s.DB, agg.Code, action, http.MethodPost, endpoint, resp.StatusCode, "", req.Header, string(bodyBytes), string(raw))
	return &parsed.MFSTransferResult, nil
}

// TransferTransaction executes a Send Money (personal SIM) or Cash In (agent SIM) via /api/gateway/transfer_transaction.
func (s *MFSService) TransferTransaction(ctx context.Context, actor *models.User, perms []string, id int64, payload MFSTransferRequest) (*MFSTransferResult, error) {
	if actor == nil || (actor.Role != models.RoleAdmin && !canManageMFSFor(actor, perms, 0)) {
		return nil, NewError(http.StatusForbidden, "admin permission required")
	}
	if payload.Amount <= 0 {
		return nil, NewError(http.StatusBadRequest, "amount must be greater than 0")
	}
	payload.Receiver = strings.TrimSpace(payload.Receiver)
	if payload.Receiver == "" {
		return nil, NewError(http.StatusBadRequest, "receiver is required")
	}
	payload.OrderID = strings.TrimSpace(payload.OrderID)
	payload.Reference = strings.TrimSpace(payload.Reference)

	return s.executeUpstreamMFSPost(ctx, actor, perms, id, "transfer_transaction", "/api/gateway/transfer_transaction", payload)
}

// CashOut executes a Cash Out (personal SIM only) via /api/gateway/cash_out.
func (s *MFSService) CashOut(ctx context.Context, actor *models.User, perms []string, id int64, payload MFSCashOutRequest) (*MFSTransferResult, error) {
	if actor == nil || (actor.Role != models.RoleAdmin && !canManageMFSFor(actor, perms, 0)) {
		return nil, NewError(http.StatusForbidden, "admin permission required")
	}
	if payload.Amount <= 0 {
		return nil, NewError(http.StatusBadRequest, "amount must be greater than 0")
	}
	payload.Receiver = strings.TrimSpace(payload.Receiver)
	if payload.Receiver == "" {
		return nil, NewError(http.StatusBadRequest, "receiver is required")
	}
	acc, err := s.loadMFS(ctx, id)
	if err != nil {
		return nil, NewError(http.StatusNotFound, "cash point not found")
	}
	if strings.EqualFold(acc.AccountType, models.MFSTypeAgent) {
		return nil, NewError(http.StatusBadRequest, "cash out is only supported for personal SIM")
	}

	return s.executeUpstreamMFSPost(ctx, actor, perms, id, "cash_out", "/api/gateway/cash_out", payload)
}

// TriggerDepositCashOut calls /api/gateway/cash_out for an incoming deposit routed through an MFS cash point.
func (s *MFSService) TriggerDepositCashOut(ctx context.Context, mfsAccountID int64, amount float64, receiver string) (*MFSTransferResult, error) {
	bodyBytes, _ := json.Marshal(MFSCashOutRequest{
		Amount:   amount,
		Receiver: strings.TrimSpace(receiver),
	})
	acc, agg, req, endpoint, err := s.prepareUpstreamMFSRequestByID(
		ctx,
		mfsAccountID,
		http.MethodPost,
		"/api/gateway/cash_out",
		bytes.NewReader(bodyBytes),
	)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(acc.AccountType, models.MFSTypeAgent) {
		return nil, NewError(http.StatusBadRequest, "cash out is only supported for personal SIM")
	}

	client := &http.Client{Timeout: 25 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "deposit_cash_out", http.MethodPost, endpoint, 0, err.Error(), req.Header, string(bodyBytes), "")
		return nil, NewError(http.StatusBadGateway, "upstream request failed: "+err.Error())
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		MFSTransferResult
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "deposit_cash_out", http.MethodPost, endpoint, resp.StatusCode, "non-JSON response", req.Header, string(bodyBytes), string(raw))
		return nil, NewError(http.StatusBadGateway, fmt.Sprintf("upstream returned non-JSON (HTTP %d)", resp.StatusCode))
	}
	if resp.StatusCode >= 400 || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected cash_out (HTTP %d)", resp.StatusCode)
		}
		RecordUpstreamLog(ctx, s.DB, agg.Code, "deposit_cash_out", http.MethodPost, endpoint, resp.StatusCode, msg, req.Header, string(bodyBytes), string(raw))
		status := http.StatusBadGateway
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = http.StatusUnprocessableEntity
		}
		return nil, NewError(status, msg)
	}

	RecordUpstreamLog(ctx, s.DB, agg.Code, "deposit_cash_out", http.MethodPost, endpoint, resp.StatusCode, "", req.Header, string(bodyBytes), string(raw))
	return &parsed.MFSTransferResult, nil
}

// CheckStatus queries the upstream aggregator's /api/gateway/status endpoint for a registered MFS number.
func (s *MFSService) CheckStatus(ctx context.Context, actor *models.User, perms []string, id int64) (*MFSStatusResult, error) {
	agg, req, endpoint, err := s.prepareUpstreamMFSRequest(ctx, actor, perms, id, http.MethodGet, "/api/gateway/status", nil)
	if err != nil {
		return nil, err
	}

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, 0, err.Error(), req.Header, "", "")
		return nil, NewError(http.StatusBadGateway, "upstream request failed: "+err.Error())
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		MFSStatusResult
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, resp.StatusCode, "non-JSON response", req.Header, "", string(raw))
		return nil, NewError(http.StatusBadGateway, fmt.Sprintf("upstream returned non-JSON (HTTP %d)", resp.StatusCode))
	}
	if resp.StatusCode >= 400 || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected status check (HTTP %d)", resp.StatusCode)
		}
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, resp.StatusCode, msg, req.Header, "", string(raw))
		status := http.StatusBadGateway
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = http.StatusUnprocessableEntity
		}
		return nil, NewError(status, msg)
	}

	RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, resp.StatusCode, "", req.Header, "", string(raw))
	return &parsed.MFSStatusResult, nil
}

var (
	mfsRoundRobinMu  sync.Mutex
	mfsRoundRobinIdx = map[string]int{}
)

func nextRoundRobinStart(key string, total int) int {
	if total <= 1 {
		return 0
	}
	mfsRoundRobinMu.Lock()
	defer mfsRoundRobinMu.Unlock()
	idx := mfsRoundRobinIdx[key] % total
	mfsRoundRobinIdx[key] = (idx + 1) % total
	return idx
}

func (s *MFSService) checkUpstreamStatusByID(ctx context.Context, id int64) (*MFSStatusResult, error) {
	_, agg, req, endpoint, err := s.prepareUpstreamMFSRequestByID(ctx, id, http.MethodGet, "/api/gateway/status", nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, 0, err.Error(), req.Header, "", "")
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		MFSStatusResult
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, resp.StatusCode, "non-JSON response", req.Header, "", string(raw))
		return nil, errors.New("sim offline or unavailable")
	}
	if resp.StatusCode >= 400 || !parsed.Success {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = fmt.Sprintf("upstream rejected status check (HTTP %d)", resp.StatusCode)
		}
		RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, resp.StatusCode, msg, req.Header, "", string(raw))
		return nil, errors.New("sim offline or unavailable")
	}
	RecordUpstreamLog(ctx, s.DB, agg.Code, "mfs_status", http.MethodGet, endpoint, resp.StatusCode, "", req.Header, "", string(raw))
	return &parsed.MFSStatusResult, nil
}

func (s *MFSService) requireAggregatorOnline(ctx context.Context) bool {
	if s.DB == nil {
		return true
	}
	raw, err := models.GetPlatformSetting(ctx, s.DB, "environment", `{"requireAggregatorOnline":true}`)
	if err != nil {
		return true
	}
	var obj struct {
		RequireAggregatorOnline *bool `json:"requireAggregatorOnline"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj.RequireAggregatorOnline == nil {
		return true
	}
	return *obj.RequireAggregatorOnline
}

// SelectOnlineMFSForChannel distributes candidate MFS numbers using round-robin
// and checks /api/gateway/status to prefer an online (active && ready) SIM.
func (s *MFSService) SelectOnlineMFSForChannel(ctx context.Context, provider, mfsType string, allowOfflineFallback bool) (*models.MFSAccount, error) {
	candidates, err := models.FindActiveMFSListForChannel(ctx, s.DB, provider, mfsType)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		if !allowOfflineFallback {
			label := provider
			if strings.TrimSpace(mfsType) != "" {
				label = provider + " (" + mfsType + ")"
			}
			return nil, NewError(http.StatusUnprocessableEntity, "no online MFS SIM is currently ready for "+label)
		}
		return nil, nil
	}

	requireAgg := s.requireAggregatorOnline(ctx)
	effectiveFallback := allowOfflineFallback || !requireAgg

	rrKey := strings.ToLower(strings.TrimSpace(provider)) + ":" + strings.ToLower(strings.TrimSpace(mfsType))
	start := nextRoundRobinStart(rrKey, len(candidates))

	agg, _ := FindPrimaryActiveAggregator(ctx, s.DB)
	if agg == nil {
		if !effectiveFallback {
			return nil, NewError(http.StatusUnprocessableEntity, "no online MFS SIM is currently ready for "+provider)
		}
		chosen := candidates[start]
		return &chosen, nil
	}

	for i := 0; i < len(candidates); i++ {
		cand := candidates[(start+i)%len(candidates)]
		// Cached status (refreshed at most every simCacheTTL, one upstream call
		// per SIM at a time) instead of a live upstream call per payment.
		st, ok := s.getCachedSIMState(ctx, cand.ID, false)
		if !ok {
			continue
		}
		if st.Active {
			chosen := cand
			return &chosen, nil
		}
	}

	if effectiveFallback {
		chosen := candidates[start]
		return &chosen, nil
	}

	return nil, NewError(http.StatusUnprocessableEntity, "no online MFS SIM is currently ready for "+provider)
}

type OnlineMFSChannel struct {
	Method    string   `json:"method"`
	MFSType   string   `json:"mfs_type"`
	Numbers   []string `json:"numbers"`
	Available int      `json:"available"`
}

// ListOnlineMFSChannels returns all MFS channels (method + mfs_type) that are available
// according to the System Settings "requireAggregatorOnline" flag.
func (s *MFSService) ListOnlineMFSChannels(ctx context.Context) ([]OnlineMFSChannel, error) {
	requireAgg := s.requireAggregatorOnline(ctx)
	agg, _ := FindPrimaryActiveAggregator(ctx, s.DB)
	if requireAgg && agg == nil {
		return []OnlineMFSChannel{}, nil
	}

	var accounts []models.MFSAccount
	if err := s.DB.WithContext(ctx).
		Where("is_active = ? AND (status = ? OR status = '')", true, models.MFSStatusApproved).
		Order("provider ASC, account_type ASC, id ASC").
		Find(&accounts).Error; err != nil {
		return nil, err
	}

	type groupKey struct {
		method  string
		mfsType string
	}
	order := make([]groupKey, 0)
	grouped := make(map[groupKey][]string)

	var states []cachedSIMState
	var oks []bool
	if requireAgg {
		states = make([]cachedSIMState, len(accounts))
		oks = make([]bool, len(accounts))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for i := range accounts {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int) {
				defer wg.Done()
				defer func() { <-sem }()
				states[i], oks[i] = s.getCachedSIMState(ctx, accounts[i].ID, false)
			}(i)
		}
		wg.Wait()
	}

	for i, acc := range accounts {
		if requireAgg {
			if st := states[i]; !oks[i] || !st.Active {
				continue
			}
		}
		k := groupKey{
			method:  strings.ToLower(strings.TrimSpace(acc.Provider)),
			mfsType: strings.ToLower(strings.TrimSpace(acc.AccountType)),
		}
		if _, exists := grouped[k]; !exists {
			order = append(order, k)
		}
		grouped[k] = append(grouped[k], acc.Number)
	}

	out := make([]OnlineMFSChannel, 0, len(order))
	for _, k := range order {
		nums := grouped[k]
		out = append(out, OnlineMFSChannel{
			Method:    k.method,
			MFSType:   k.mfsType,
			Numbers:   nums,
			Available: len(nums),
		})
	}
	return out, nil
}

type cachedSIMState struct {
	Active       bool
	Ready        bool
	Balance      float64
	HasBalance   bool
	CheckedAt    time.Time
}

const simCacheTTL = 15 * time.Second

var (
	simCacheMu sync.RWMutex
	simCache   = map[int64]cachedSIMState{}
)

func SetCachedSIMBalance(simID int64, balance float64) {
	simCacheMu.Lock()
	defer simCacheMu.Unlock()
	st := simCache[simID]
	st.Balance = balance
	st.HasBalance = true
	st.CheckedAt = time.Now()
	simCache[simID] = st
}

func AdjustCachedSIMBalance(simID int64, delta float64) {
	simCacheMu.Lock()
	defer simCacheMu.Unlock()
	st, ok := simCache[simID]
	if !ok || !st.HasBalance {
		return
	}
	st.Balance += delta
	if st.Balance < 0 {
		st.Balance = 0
	}
	simCache[simID] = st
}

func InvalidateSIMCache(simID int64) {
	simCacheMu.Lock()
	defer simCacheMu.Unlock()
	delete(simCache, simID)
}

// simOfflineTTL is how long a failed/offline status check is remembered, so a
// dead SIM is not re-queried upstream on every single request.
const simOfflineTTL = 5 * time.Second

var simLocks sync.Map // simID -> *sync.Mutex (one upstream check per SIM at a time)

func (s *MFSService) getCachedSIMState(ctx context.Context, simID int64, needBalance bool) (cachedSIMState, bool) {
	fresh := func() (cachedSIMState, bool, bool) {
		simCacheMu.RLock()
		st, ok := simCache[simID]
		simCacheMu.RUnlock()
		if !ok {
			return st, false, false
		}
		ttl := simCacheTTL
		if !st.Active {
			ttl = simOfflineTTL
		}
		usable := time.Since(st.CheckedAt) < ttl && (!needBalance || st.HasBalance || !st.Active)
		return st, ok, usable
	}
	if st, _, usable := fresh(); usable {
		return st, st.Active
	}

	// Many requests may find the same SIM stale at once; only one of them asks
	// the aggregator, the rest wait and reuse its answer.
	lk, _ := simLocks.LoadOrStore(simID, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	st, _, usable := fresh()
	if usable {
		return st, st.Active
	}

	balRes, err := s.checkUpstreamBalanceByID(ctx, simID)
	if err != nil || balRes == nil || !balRes.Success {
		simCacheMu.Lock()
		simCache[simID] = cachedSIMState{CheckedAt: time.Now()}
		simCacheMu.Unlock()
		return cachedSIMState{}, false
	}
	next := cachedSIMState{
		Active:     true,
		Ready:      true,
		Balance:    balRes.Balance,
		HasBalance: true,
		CheckedAt:  time.Now(),
	}

	simCacheMu.Lock()
	simCache[simID] = next
	simCacheMu.Unlock()
	return next, true
}

// SelectWithdrawalSIM selects an online SIM matching the requested provider & mfsType
// (Personal -> Send Money, Agent -> Cash In) that has sufficient balance (>= requiredAmount),
// using the short-TTL in-memory cache with no offline fallback.
// SelectWithdrawalSIM chooses an online Personal MFS SIM with enough balance for a withdrawal.
// Upstream /api/gateway/cash_out requires sim-type: personal.
func (s *MFSService) SelectWithdrawalSIM(ctx context.Context, provider, mfsType string, requiredAmount float64) (*models.MFSAccount, error) {
	wantType := strings.ToLower(strings.TrimSpace(mfsType))
	if wantType != models.MFSTypePersonal {
		return nil, NewError(http.StatusBadRequest, "withdrawals are only supported for personal numbers (mfs_type must be personal)")
	}
	candidates, err := models.FindActiveMFSListForChannel(ctx, s.DB, provider, models.MFSTypePersonal)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, NewError(http.StatusUnprocessableEntity, "no online personal "+provider+" SIM is currently ready")
	}
	agg, _ := FindPrimaryActiveAggregator(ctx, s.DB)
	if agg == nil {
		return nil, NewError(http.StatusUnprocessableEntity, "no online MFS SIM is currently ready for "+provider)
	}

	rrKey := "wdl:" + strings.ToLower(strings.TrimSpace(provider)) + ":" + wantType
	start := nextRoundRobinStart(rrKey, len(candidates))

	anyOnline := false
	for i := 0; i < len(candidates); i++ {
		cand := candidates[(start+i)%len(candidates)]
		st, ok := s.getCachedSIMState(ctx, cand.ID, true)
		if !ok || !st.Active {
			continue
		}
		anyOnline = true
		if st.HasBalance && st.Balance >= requiredAmount {
			chosen := cand
			return &chosen, nil
		}
	}

	if anyOnline {
		return nil, NewError(http.StatusUnprocessableEntity, fmt.Sprintf("no online %s SIM has sufficient balance (৳%.0f required)", provider, requiredAmount))
	}
	return nil, NewError(http.StatusUnprocessableEntity, "no online MFS SIM is currently ready for "+provider)
}

// SendWithdrawalOnSIM dispatches /api/gateway/transfer_transaction on a specific Personal SIM.
func (s *MFSService) SendWithdrawalOnSIM(ctx context.Context, mfsAccountID int64, receiverMFSType, receiverNumber string, amount float64, reference string) (*MFSTransferResult, error) {
	if !strings.EqualFold(strings.TrimSpace(receiverMFSType), models.MFSTypePersonal) {
		return nil, NewError(http.StatusBadRequest, "withdrawals are only supported for personal numbers")
	}
	res, err := s.executeUpstreamMFSPostByID(
		ctx,
		mfsAccountID,
		"withdrawal_transfer",
		"/api/gateway/transfer_transaction",
		MFSTransferRequest{
			OrderID:   strings.TrimSpace(reference),
			Amount:    amount,
			Receiver:  strings.TrimSpace(receiverNumber),
			Reference: "",
		},
	)
	if err != nil {
		InvalidateSIMCache(mfsAccountID)
		return nil, err
	}
	if res != nil && res.Balance > 0 {
		SetCachedSIMBalance(mfsAccountID, res.Balance)
	} else {
		AdjustCachedSIMBalance(mfsAccountID, -amount)
	}
	return res, nil
}

// saveHistoryEntries upserts upstream panel history items into upstream_history_entries keyed by txn_id.
func (s *MFSService) saveHistoryEntries(ctx context.Context, mfsAccountID int64, aggregatorCode string, res *MFSHistoryResult) {
	if s.DB == nil || res == nil || len(res.History) == 0 {
		return
	}
	fallbackMSISDN := models.NormalizeMFSNumber(res.SimNumber)
	seen := make(map[string]struct{}, len(res.History))
	entries := make([]models.UpstreamHistoryEntry, 0, len(res.History))
	now := time.Now()
	for _, item := range res.History {
		txnID := strings.ToUpper(strings.TrimSpace(item.TxnID))
		if txnID == "" {
			continue
		}
		if _, dup := seen[txnID]; dup {
			continue
		}
		seen[txnID] = struct{}{}
		msisdn := models.NormalizeMFSNumber(item.MSISDN)
		if msisdn == "" {
			msisdn = fallbackMSISDN
		}
		ts := int64(item.CreatedAt)
		if ts <= 0 {
			ts = now.Unix()
		}
		entries = append(entries, models.UpstreamHistoryEntry{
			MFSAccountID:      mfsAccountID,
			AggregatorCode:    strings.TrimSpace(aggregatorCode),
			UpstreamID:        item.ID,
			Operator:          strings.TrimSpace(item.Operator),
			AccountType:       strings.TrimSpace(item.AccountType),
			MSISDN:            msisdn,
			TxnID:             txnID,
			Direction:         strings.TrimSpace(item.Direction),
			TxnType:           strings.TrimSpace(item.TxnType),
			Amount:            item.Amount,
			Fee:               item.Fee,
			Counterparty:      strings.TrimSpace(item.Counterparty),
			BalanceAfter:      item.BalanceAfter,
			Source:            strings.TrimSpace(item.Source),
			UpstreamCreatedAt: ts,
			CreatedAt:         now,
			UpdatedAt:         now,
		})
	}
	if len(entries) == 0 {
		return
	}
	_ = s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "txn_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"mfs_account_id", "aggregator_code", "upstream_id", "operator",
			"account_type", "msisdn", "direction", "txn_type", "amount",
			"fee", "counterparty", "balance_after", "source", "upstream_created_at", "updated_at",
		}),
	}).CreateInBatches(&entries, 100).Error
}

// findHistoryEntryInCache checks the local upstream_history_entries table first
// before querying the upstream aggregator's /api/gateway/history endpoint.
func (s *MFSService) findHistoryEntryInCache(ctx context.Context, mfsAccountID int64, trxID string, expectedAmount float64, incomingOnly bool) bool {
	if s.DB == nil {
		return false
	}
	wantTrx := strings.ToUpper(strings.TrimSpace(trxID))
	if wantTrx == "" {
		return false
	}
	var entry models.UpstreamHistoryEntry
	if err := s.DB.WithContext(ctx).
		Where("UPPER(txn_id) = ?", wantTrx).
		First(&entry).Error; err != nil {
		return false
	}
	if incomingOnly && isOutgoingDirection(entry.Direction) {
		return false
	}
	if math.Abs(entry.Amount-expectedAmount) >= 0.01 {
		return false
	}
	if mfsAccountID > 0 {
		if entry.MFSAccountID == mfsAccountID {
			return true
		}
		var acc models.MFSAccount
		if err := s.DB.WithContext(ctx).Select("id, number").First(&acc, mfsAccountID).Error; err == nil {
			simNorm := models.NormalizeMFSNumber(acc.Number)
			entryNorm := models.NormalizeMFSNumber(entry.MSISDN)
			if simNorm != "" && entryNorm != "" && simNorm == entryNorm {
				return true
			}
		}
		if entry.MFSAccountID != 0 {
			return false
		}
	}
	return true
}

// VerifyTransferInHistory checks the local cached panel history first and falls back to
// fetching /api/gateway/history?limit=50 (at most once per minute per SIM) to verify
// that both TrxID and amount match.
func (s *MFSService) VerifyTransferInHistory(ctx context.Context, mfsAccountID int64, trxID string, expectedAmount float64) bool {
	wantTrx := strings.TrimSpace(trxID)
	if wantTrx == "" {
		return false
	}
	if s.findHistoryEntryInCache(ctx, mfsAccountID, wantTrx, expectedAmount, false) {
		return true
	}
	if !CanCallHistoryUpstream(mfsAccountID, time.Minute) {
		return false
	}
	hist, err := s.GetHistoryByID(ctx, mfsAccountID, 50, "")
	if err != nil || hist == nil {
		return false
	}
	return matchHistoryItems(hist.History, wantTrx, expectedAmount, false)
}

// CheckIncomingPaymentCachedOnly checks only the local upstream_history_entries table
// without making any upstream HTTP call.
func (s *MFSService) CheckIncomingPaymentCachedOnly(ctx context.Context, mfsAccountID int64, trxID string, expectedAmount float64) bool {
	return s.findHistoryEntryInCache(ctx, mfsAccountID, trxID, expectedAmount, true)
}

func matchHistoryItems(items []MFSHistoryItem, wantTrx string, expectedAmount float64, incomingOnly bool) bool {
	for _, item := range items {
		if !strings.EqualFold(strings.TrimSpace(item.TxnID), wantTrx) {
			continue
		}
		if incomingOnly && isOutgoingDirection(item.Direction) {
			continue
		}
		if math.Abs(item.Amount-expectedAmount) < 0.01 {
			return true
		}
	}
	return false
}

// CheckIncomingPaymentOnce checks:
// 1. Local upstream_history_entries table first.
// 2. Upstream GET /api/gateway/history?limit=50 (at most once per minute per SIM, without trxid),
//    caching all 50 results and searching for wantTrx + expectedAmount locally.
func (s *MFSService) CheckIncomingPaymentOnce(ctx context.Context, mfsAccountID int64, trxID string, expectedAmount float64) (bool, error) {
	wantTrx := strings.TrimSpace(trxID)
	if wantTrx == "" {
		return false, nil
	}
	if s.findHistoryEntryInCache(ctx, mfsAccountID, wantTrx, expectedAmount, true) {
		return true, nil
	}
	if !CanCallHistoryUpstream(mfsAccountID, time.Minute) {
		return false, nil
	}
	hist, err := s.GetHistoryByID(ctx, mfsAccountID, 50, "")
	if err == nil && hist != nil && matchHistoryItems(hist.History, wantTrx, expectedAmount, true) {
		return true, nil
	}
	return false, err
}

// VerifyIncomingPayment checks the local cached upstream history first, then waits
// verifyDelay (configured in System Settings) before fetching GET /api/gateway/history?limit=50
// (without trxid) at most once per minute per SIM and searching the 50 results for the TrxID.
// If not yet found or within the 1-minute cooldown, the background panel history syncer completes it on the next cycle.
func (s *MFSService) VerifyIncomingPayment(ctx context.Context, mfsAccountID int64, trxID string, expectedAmount float64, verifyDelay time.Duration) (bool, error) {
	wantTrx := strings.TrimSpace(trxID)
	if wantTrx == "" {
		return false, nil
	}
	if s.findHistoryEntryInCache(ctx, mfsAccountID, wantTrx, expectedAmount, true) {
		return true, nil
	}
	if verifyDelay > 0 {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(verifyDelay):
		}
		if s.findHistoryEntryInCache(ctx, mfsAccountID, wantTrx, expectedAmount, true) {
			return true, nil
		}
	}
	if !CanCallHistoryUpstream(mfsAccountID, time.Minute) {
		return false, nil
	}
	hist, err := s.GetHistoryByID(ctx, mfsAccountID, 50, "")
	if err != nil {
		return false, err
	}
	if hist != nil && matchHistoryItems(hist.History, wantTrx, expectedAmount, true) {
		return true, nil
	}
	return false, nil
}

func isOutgoingDirection(d string) bool {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "out", "outgoing", "debit", "dr", "sent", "send":
		return true
	}
	return false
}

// ExecuteWithdrawalPayout selects an online SIM matching the requested provider & mfsType
// (Personal -> Send Money, Agent -> Cash In) and dispatches /api/gateway/transfer_transaction.
func (s *MFSService) ExecuteWithdrawalPayout(
	ctx context.Context,
	provider string,
	mfsType string,
	receiverNumber string,
	amount float64,
	reference string,
) (int64, *MFSTransferResult, error) {
	acc, err := s.SelectWithdrawalSIM(ctx, provider, mfsType, amount)
	if err != nil {
		return 0, nil, err
	}
	res, err := s.SendWithdrawalOnSIM(ctx, acc.ID, mfsType, receiverNumber, amount, reference)
	if err != nil {
		return 0, nil, err
	}
	return acc.ID, res, nil
}
