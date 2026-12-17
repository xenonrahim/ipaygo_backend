package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"backend/models"
	"backend/services"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Payment session statuses.
const (
	sessInitiated = "initiated"
	sessVerifying = "verifying"
	sessCompleted = "completed"
	sessFailed    = "failed"
	sessPending   = "pending"
	sessCancelled = "cancelled"
)

var trxIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{4,64}$`)

var (
	errTrxInvalid   = errors.New("transaction ID must be 4-64 letters or digits")
	errTrxUsed      = errors.New("this transaction ID has already been used for another payment")
	errSessBusy     = errors.New("this payment is already being verified")
	errSessExpired  = errors.New("payment time expired — this session is now pending")
	errSessNotFound = errors.New("payment session not found")
)

// claimTrxForSession atomically moves a session from initiated/failed to verifying
// with the given TrxID. It refuses a TrxID that another session is verifying or has
// completed, and refuses a session that is already verifying, so the same payment can
// never be settled twice.
func (pc *PaymentController) claimTrxForSession(ctx context.Context, sess *models.PaymentSession, trxID string) error {
	if pc.expireIfTimedOut(ctx, sess, time.Now()) {
		return errSessExpired
	}
	trxID = strings.TrimSpace(trxID)
	if !trxIDPattern.MatchString(trxID) {
		return errTrxInvalid
	}
	now := time.Now()
	q := pc.DB.WithContext(ctx).Model(pc.sessionModel(sess.TestMode)).
		Where("id = ? AND status IN ?", sess.ID, []string{sessInitiated, sessFailed, sessPending})
	if !sess.TestMode {
		q = q.Where(`NOT EXISTS (SELECT 1 FROM payment_sessions p2
			WHERE UPPER(p2.trx_id) = UPPER(?) AND p2.id <> ? AND p2.status IN ?)`,
			trxID, sess.ID, []string{sessVerifying, sessPending, sessCompleted})
	}
	res := q.Updates(map[string]any{"trx_id": trxID, "status": sessVerifying, "updated_at": now})
	if res.Error != nil {
		// A unique-index violation means another session grabbed this TrxID first.
		if strings.Contains(strings.ToLower(res.Error.Error()), "duplicate key") {
			return errTrxUsed
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		var cur models.PaymentSession
		if sess.TestMode {
			var sbx models.SandboxPaymentSession
			if err := pc.DB.WithContext(ctx).First(&sbx, sess.ID).Error; err != nil {
				return errSessNotFound
			}
			cur = sbx.ToPaymentSession()
		} else {
			if err := pc.DB.WithContext(ctx).First(&cur, sess.ID).Error; err != nil {
				return errSessNotFound
			}
		}
		*sess = cur
		switch cur.Status {
		case sessCompleted:
			if !strings.EqualFold(strings.TrimSpace(cur.TrxID), trxID) {
				return errTrxUsed
			}
			return nil // caller returns the completed session as-is
		case sessVerifying:
			return errSessBusy
		default:
			return errTrxUsed
		}
	}
	sess.TrxID = trxID
	sess.Status = sessVerifying
	sess.UpdatedAt = now
	return nil
}

func trxClaimHTTPStatus(err error) int {
	switch {
	case errors.Is(err, errTrxInvalid):
		return http.StatusBadRequest
	case errors.Is(err, errSessNotFound):
		return http.StatusNotFound
	case errors.Is(err, errTrxUsed), errors.Is(err, errSessBusy):
		return http.StatusConflict
	case errors.Is(err, errSessExpired):
		return http.StatusGone
	default:
		return http.StatusInternalServerError
	}
}

// verifyAndSettle runs in the background after a TrxID is submitted.
//
//   - Sandbox sessions are simulated: the checkout shows "completed" but no real
//     money moves; the underlying ledger deposit is cancelled.
//   - Live sessions are checked against the upstream aggregator history for the
//     receiving SIM. Only a matching TrxID + amount approves the deposit.
//     If not found yet (or upstream is unreachable), the session stays
//     "verifying" (and the ledger transaction stays "processing") while
//     sweepPendingLiveSessions continues polling /api/gateway/history and
//     admins are notified. It is only marked "failed" if an admin rejects it.
func (pc *PaymentController) verifyAndSettle(s models.PaymentSession) {
	_, verifyDelay := LoadHistorySyncSettings(context.Background(), pc.DB)
	timeout := verifyDelay + 45*time.Second
	if timeout < 2*time.Minute {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if s.TestMode {
		time.Sleep(3 * time.Second)
		upperTrx := strings.ToUpper(strings.TrimSpace(s.TrxID))
		if strings.Contains(upperTrx, "FAIL") || strings.Contains(upperTrx, "REJECT") {
			pc.setSessionStatus(ctx, s, sessFailed)
			return
		}
		if upperTrx == "TRXSUCCESS" || strings.Contains(upperTrx, "SUCCESS") {
			if s.MerchantID > 0 && s.Amount > 0 {
				_ = pc.DB.WithContext(ctx).Model(&models.User{}).
					Where("id = ?", s.MerchantID).
					Update("sandbox_balance", gorm.Expr("sandbox_balance + ?", s.Amount)).Error
			}
			pc.setSessionStatus(ctx, s, sessCompleted)
			return
		}
		mfs := &services.MFSService{DB: pc.DB}
		if mfs.CheckIncomingPaymentCachedOnly(ctx, 0, s.TrxID, s.Amount) {
			if s.MerchantID > 0 && s.Amount > 0 {
				_ = pc.DB.WithContext(ctx).Model(&models.User{}).
					Where("id = ?", s.MerchantID).
					Update("sandbox_balance", gorm.Expr("sandbox_balance + ?", s.Amount)).Error
			}
			pc.setSessionStatus(ctx, s, sessCompleted)
			return
		}
		// Any other TrxID in sandbox simulates an unconfirmed payment that stays pending.
		pc.setSessionStatus(ctx, s, sessPending)
		return
	}

	if s.MFSAccountID == nil || *s.MFSAccountID == 0 {
		pc.flagForManualReview(ctx, s, "no receiving SIM is linked to this payment")
		return
	}

	mfs := &services.MFSService{DB: pc.DB}
	found, upstreamErr := mfs.VerifyIncomingPayment(ctx, *s.MFSAccountID, s.TrxID, s.Amount, verifyDelay)
	if !found {
		if upstreamErr != nil {
			pc.flagForManualReview(ctx, s, "upstream verification failed: "+upstreamErr.Error())
			return
		}
		pc.flagForManualReview(ctx, s, "TrxID not yet found in upstream history; continuing background check")
		return
	}

	if s.TransactionID > 0 {
		_, _, err := models.ApproveTransaction(ctx, pc.DB, s.TransactionID, s.MerchantID,
			"Auto-verified TrxID "+s.TrxID+" via upstream history")
		if errors.Is(err, models.ErrNotPending) {
			// Already settled by someone else: mirror what actually happened to
			// the ledger row instead of assuming success.
			var bt models.BalanceTransaction
			if lerr := pc.DB.WithContext(ctx).Select("id, status").First(&bt, s.TransactionID).Error; lerr == nil && bt.Status == models.StatusCompleted {
				pc.setSessionStatus(ctx, s, sessCompleted)
			} else {
				pc.setSessionStatus(ctx, s, sessFailed)
			}
			return
		}
		if err != nil {
			log.Printf("payment %s: approve txn %d failed: %v", s.Token, s.TransactionID, err)
			pc.flagForManualReview(ctx, s, "TrxID verified but ledger approval failed: "+err.Error())
			return
		}
	}
	pc.setSessionStatus(ctx, s, sessCompleted)
}

func (pc *PaymentController) flagForManualReview(ctx context.Context, s models.PaymentSession, reason string) {
	log.Printf("payment %s needs manual review: %s", s.Token, reason)
	var tid *int64
	if s.TransactionID > 0 {
		id := s.TransactionID
		tid = &id
	}
	models.NotifyAdmins(ctx, pc.DB,
		"Payment needs manual verification",
		fmt.Sprintf("%s · ৳%.0f · TrxID %s — %s", s.Reference, s.Amount, s.TrxID, reason),
		"warning", "/transactions", tid)
}

func (pc *PaymentController) setSessionStatus(ctx context.Context, s models.PaymentSession, status string) {
	_ = pc.DB.WithContext(ctx).Model(pc.sessionModel(s.TestMode)).Where("id = ?", s.ID).Updates(map[string]any{
		"status":     status,
		"updated_at": time.Now(),
	}).Error
	s.Status = status
	if s.TransactionID > 0 && !s.TestMode {
		switch status {
		case sessFailed:
			_ = pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
				Where("id = ? AND status IN ?", s.TransactionID, []string{models.StatusPending, models.StatusProcessing}).
				Updates(map[string]any{
					"status": models.StatusFailed,
					"note":   "TrxID " + s.TrxID + " not found in upstream history",
				}).Error
		case sessPending:
			_ = pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
				Where("id = ? AND status IN ?", s.TransactionID, []string{models.StatusProcessing, models.StatusFailed}).
				Updates(map[string]any{
					"status": models.StatusPending,
				}).Error
		case sessCancelled:
			_ = pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
				Where("id = ? AND status IN ?", s.TransactionID, []string{models.StatusPending, models.StatusProcessing, models.StatusFailed}).
				Updates(map[string]any{
					"status": models.StatusCancelled,
				}).Error
		}
	}
	switch status {
	case sessCompleted:
		services.DispatchMerchantWebhook(pc.DB, s.MerchantID, "deposit.completed", h2hPaymentPayload(s), s.TestMode)
		services.HitSuccessURL(s)
	case sessFailed:
		services.DispatchMerchantWebhook(pc.DB, s.MerchantID, "deposit.failed", h2hPaymentPayload(s), s.TestMode)
	case sessCancelled:
		services.DispatchMerchantWebhook(pc.DB, s.MerchantID, "payment.cancelled", h2hPaymentPayload(s), s.TestMode)
	case sessPending:
		services.DispatchMerchantWebhook(pc.DB, s.MerchantID, "payment.pending", h2hPaymentPayload(s), s.TestMode)
	}
	if pc.Hub == nil {
		return
	}
	pc.Hub.Broadcast(s.Token, gin.H{
		"type":         "status",
		"status":       status,
		"trx_id":       s.TrxID,
		"reference":    s.Reference,
		"redirect_url": s.RedirectURL,
		"success_url":  s.SuccessURL,
		"expires_at":   s.ExpiresAt,
	})
	pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
}

// expireIfTimedOut transitions an unfinished session to "pending" once its
// expiration time has passed. Returns true when the session is now pending.
func (pc *PaymentController) expireIfTimedOut(ctx context.Context, sess *models.PaymentSession, asOf time.Time) bool {
	if sess == nil {
		return false
	}
	if sess.Status == sessCompleted || sess.Status == sessPending {
		return sess.Status == sessPending
	}
	exp := sess.EffectiveExpiresAt()
	if exp.IsZero() || asOf.Before(exp) {
		return false
	}
	now := time.Now()
	res := pc.DB.WithContext(ctx).Model(pc.sessionModel(sess.TestMode)).
		Where("id = ? AND status IN ?", sess.ID, []string{sessInitiated, sessVerifying, sessFailed}).
		Updates(map[string]any{
			"status":     sessPending,
			"updated_at": now,
		})
	if res.Error != nil {
		return false
	}
	if res.RowsAffected > 0 {
		sess.Status = sessPending
		sess.UpdatedAt = now
		services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.pending", h2hPaymentPayload(*sess), sess.TestMode)
		if pc.Hub != nil {
			pc.Hub.Broadcast(sess.Token, gin.H{
				"type":         "status",
				"status":       sessPending,
				"trx_id":       sess.TrxID,
				"reference":    sess.Reference,
				"redirect_url": sess.RedirectURL,
				"success_url":  sess.SuccessURL,
				"expires_at":   sess.ExpiresAt,
			})
			pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
		}
		return true
	}
	if sess.TestMode {
		var sbx models.SandboxPaymentSession
		if err := pc.DB.WithContext(ctx).First(&sbx, sess.ID).Error; err == nil {
			*sess = sbx.ToPaymentSession()
		}
	} else {
		var fresh models.PaymentSession
		if err := pc.DB.WithContext(ctx).First(&fresh, sess.ID).Error; err == nil {
			*sess = fresh
		}
	}
	return sess.Status == sessPending
}

func (pc *PaymentController) runExpirySweepOnce(ctx context.Context, now time.Time) {
	var expired []models.PaymentSession
	cutoff := now.Add(-models.DefaultPaymentTimeout)
	err := pc.DB.WithContext(ctx).
		Where("status IN ?", []string{sessInitiated, sessVerifying, sessFailed}).
		Where("(expires_at IS NOT NULL AND expires_at <= ?) OR (expires_at IS NULL AND created_at <= ?)", now, cutoff).
		Limit(100).
		Find(&expired).Error
	if err == nil {
		for i := range expired {
			pc.expireIfTimedOut(ctx, &expired[i], now)
		}
	}
	var expiredSandbox []models.SandboxPaymentSession
	if sErr := pc.DB.WithContext(ctx).
		Where("status IN ?", []string{sessInitiated, sessVerifying, sessFailed}).
		Where("(expires_at IS NOT NULL AND expires_at <= ?) OR (expires_at IS NULL AND created_at <= ?)", now, cutoff).
		Limit(100).
		Find(&expiredSandbox).Error; sErr == nil {
		for i := range expiredSandbox {
			conv := expiredSandbox[i].ToPaymentSession()
			pc.expireIfTimedOut(ctx, &conv, now)
		}
	}
	pc.sweepPendingLiveSessions(ctx, now)
}

// StartExpirySweeper periodically marks timed-out checkout sessions as pending
// even if the customer closed the browser tab before the countdown finished,
// and starts the panel history syncer and waiting withdrawal payout sweeper.
func (pc *PaymentController) StartExpirySweeper(ctx context.Context) {
	pc.startPanelHistorySyncer(ctx)
	go func() {
		balSvc := pc.Balance
		if balSvc == nil {
			balSvc = &services.BalanceService{DB: pc.DB, Hub: pc.Hub}
		}

		// Run an initial withdrawal sweep shortly after startup so waiting payouts don't wait for the first tick.
		select {
		case <-ctx.Done():
			return
		case <-time.After(4 * time.Second):
			if _, enabled := services.GetCronConfig(ctx, pc.DB, "waiting_withdrawal_payout"); enabled {
				start := time.Now()
				balSvc.SweepWaitingWithdrawals(ctx)
				services.RecordCronRun(ctx, pc.DB, "waiting_withdrawal_payout", time.Since(start), "Startup sweep")
			}
		}

		lastExpiryAt := time.Time{}
		lastWithdrawalAt := time.Now()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				expInterval, expEnabled := services.GetCronConfig(ctx, pc.DB, "expiry_session_sweeper")
				if expEnabled && (lastExpiryAt.IsZero() || now.Sub(lastExpiryAt) >= expInterval) {
					start := time.Now()
					pc.runExpirySweepOnce(ctx, now)
					services.RecordCronRun(ctx, pc.DB, "expiry_session_sweeper", time.Since(start), "Scheduled sweep")
					lastExpiryAt = time.Now()
				}

				wdlInterval, wdlEnabled := services.GetCronConfig(ctx, pc.DB, "waiting_withdrawal_payout")
				if wdlEnabled && now.Sub(lastWithdrawalAt) >= wdlInterval {
					lastWithdrawalAt = time.Now()
					go func() {
						start := time.Now()
						balSvc.SweepWaitingWithdrawals(ctx)
						services.RecordCronRun(ctx, pc.DB, "waiting_withdrawal_payout", time.Since(start), "Scheduled sweep")
					}()
				}
			}
		}
	}()
}

// startPanelHistorySyncer syncs the latest 50 transactions from the upstream
// aggregator panel on the configured interval for all active approved SIMs
// and stores them in upstream_history_entries so both live and demo deposits
// can verify immediately against local cached panel history.
func (pc *PaymentController) startPanelHistorySyncer(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		if _, enabled := services.GetCronConfig(ctx, pc.DB, "panel_history_sync"); enabled {
			start := time.Now()
			pc.syncAllActivePanelHistory(ctx)
			services.RecordCronRun(ctx, pc.DB, "panel_history_sync", time.Since(start), "Startup sync")
		}
		lastSyncAt := time.Now()

		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				interval, enabled := services.GetCronConfig(ctx, pc.DB, "panel_history_sync")
				if enabled && now.Sub(lastSyncAt) >= interval {
					start := time.Now()
					pc.syncAllActivePanelHistory(ctx)
					services.RecordCronRun(ctx, pc.DB, "panel_history_sync", time.Since(start), "Scheduled sync")
					lastSyncAt = time.Now()
				}
			}
		}
	}()
}

func (pc *PaymentController) syncAllActivePanelHistory(ctx context.Context) {
	services.PruneOldUpstreamLogs(ctx, pc.DB, false)
	var accounts []models.MFSAccount
	if err := pc.DB.WithContext(ctx).
		Where("status = ? AND is_active = ?", models.MFSStatusApproved, true).
		Order("id ASC").
		Find(&accounts).Error; err != nil || len(accounts) == 0 {
		return
	}

	mfs := &services.MFSService{DB: pc.DB}
	const maxWorkers = 10
	sem := make(chan struct{}, maxWorkers)
	var wg sync.WaitGroup

	for _, acc := range accounts {
		if ctx.Err() != nil {
			break
		}
		if !services.CanCallHistoryUpstream(acc.ID, time.Minute) {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(account models.MFSAccount) {
			defer wg.Done()
			defer func() { <-sem }()
			accCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			_, _ = mfs.GetHistoryByID(accCtx, account.ID, 50, "")
		}(acc)
	}
	wg.Wait()

	sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pc.sweepPendingLiveSessions(sweepCtx, time.Now())
}

// sweepPendingLiveSessions checks pending/verifying live sessions that already have
// a TrxID against the local upstream_history_entries cache (populated by
// startPanelHistorySyncer) and auto-completes them without extra upstream API calls.
func (pc *PaymentController) sweepPendingLiveSessions(ctx context.Context, now time.Time) {
	var pending []models.PaymentSession
	cutoff := now.Add(-24 * time.Hour)
	if err := pc.DB.WithContext(ctx).
		Where("status IN ? AND trx_id <> '' AND mfs_account_id IS NOT NULL AND mfs_account_id > 0 AND created_at >= ?",
			[]string{sessPending, sessVerifying}, cutoff).
		Order("id DESC").
		Limit(200).
		Find(&pending).Error; err == nil && len(pending) > 0 {
		mfs := &services.MFSService{DB: pc.DB}
		for _, s := range pending {
			if s.TransactionID > 0 {
				var bt models.BalanceTransaction
				if lerr := pc.DB.WithContext(ctx).Select("id, status").First(&bt, s.TransactionID).Error; lerr == nil && bt.Status == models.StatusCompleted {
					pc.setSessionStatus(ctx, s, sessCompleted)
					continue
				}
			}
			if s.MFSAccountID == nil || *s.MFSAccountID <= 0 {
				continue
			}
			checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			found := mfs.CheckIncomingPaymentCachedOnly(checkCtx, *s.MFSAccountID, s.TrxID, s.Amount)
			cancel()
			if !found {
				continue
			}
			if s.TransactionID > 0 {
				_, _, appErr := models.ApproveTransaction(ctx, pc.DB, s.TransactionID, s.MerchantID,
					"Auto-verified TrxID "+s.TrxID+" via upstream history")
				if errors.Is(appErr, models.ErrNotPending) {
					var bt models.BalanceTransaction
					if lerr := pc.DB.WithContext(ctx).Select("id, status").First(&bt, s.TransactionID).Error; lerr == nil && bt.Status == models.StatusCompleted {
						pc.setSessionStatus(ctx, s, sessCompleted)
					} else {
						pc.setSessionStatus(ctx, s, sessFailed)
					}
					continue
				}
				if appErr != nil {
					log.Printf("sweep pending payment %s: approve txn %d failed: %v", s.Token, s.TransactionID, appErr)
					continue
				}
			}
			pc.setSessionStatus(ctx, s, sessCompleted)
		}
	}

	var sentWithdrawals []models.BalanceTransaction
	if err := pc.DB.WithContext(ctx).
		Where("kind = ? AND status IN ? AND upstream_trxid <> '' AND created_at >= ?",
			models.TxnWithdrawal, []string{models.StatusProcessing, models.StatusPending}, cutoff).
		Order("id DESC").
		Limit(50).
		Find(&sentWithdrawals).Error; err == nil && len(sentWithdrawals) > 0 {
		for _, w := range sentWithdrawals {
			trxID := strings.TrimSpace(w.UpstreamTrxID)
			if trxID == "" {
				continue
			}
			if approvedUser, approvedTxn, appErr := models.ApproveTransaction(ctx, pc.DB, w.ID, w.UserID, "Auto-verified payout · TrxID: "+trxID); appErr == nil && approvedTxn != nil {
				balAfter := 0.0
				if approvedUser != nil {
					balAfter = approvedUser.Balance
				}
				services.DispatchMerchantWebhook(pc.DB, approvedTxn.UserID, "withdrawal.completed", map[string]any{
					"reference":     approvedTxn.Reference,
					"amount":        approvedTxn.Amount,
					"charge_amount": approvedTxn.ChargeAmount,
					"method":        approvedTxn.Method,
					"mfs_type":      approvedTxn.MFSType,
					"mfs_number":    approvedTxn.MFSNumber,
					"trx_id":        trxID,
					"balance_after": balAfter,
					"status":        approvedTxn.Status,
				}, false)
				if pc.Hub != nil {
					pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
				}
			}
		}
	}
}

// startTrxVerification claims the TrxID and kicks off background verification.
// It returns the (possibly refreshed) session.
func (pc *PaymentController) startTrxVerification(ctx context.Context, sess *models.PaymentSession, trxID string) error {
	if err := pc.claimTrxForSession(ctx, sess, trxID); err != nil {
		return err
	}
	if sess.Status != sessVerifying {
		return nil // already completed
	}
	if sess.TransactionID > 0 && !sess.TestMode {
		_ = pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
			Where("id = ? AND status IN ?", sess.TransactionID, []string{models.StatusPending, models.StatusProcessing, models.StatusFailed}).
			Updates(map[string]any{
				"status": models.StatusProcessing,
				"note":   "Verifying TrxID " + sess.TrxID,
			}).Error
	}
	if pc.Hub != nil {
		pc.Hub.Broadcast(sess.Token, gin.H{"type": "status", "status": sessVerifying, "trx_id": sess.TrxID})
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.verifying", h2hPaymentPayload(*sess), sess.TestMode)
	go pc.verifyAndSettle(*sess)
	return nil
}

// updateAndVerifyH2HSession updates trx_id, amount, and/or from_number on any
// non-completed H2H session (initiated, verifying/processing, failed, pending)
// and re-runs verification.
func (pc *PaymentController) updateAndVerifyH2HSession(ctx context.Context, sess *models.PaymentSession, trxID string, newAmount *float64, fromNumber string) error {
	if sess.Status == sessCompleted {
		return errors.New("payment is already completed and cannot be updated")
	}
	trxID = strings.TrimSpace(trxID)
	if trxID == "" {
		trxID = strings.TrimSpace(sess.TrxID)
	}
	if !trxIDPattern.MatchString(trxID) {
		return errTrxInvalid
	}

	now := time.Now()
	updates := map[string]any{
		"trx_id":     trxID,
		"status":     sessVerifying,
		"updated_at": now,
	}
	if newAmount != nil {
		updates["amount"] = *newAmount
	}
	if fn := strings.TrimSpace(fromNumber); fn != "" {
		normFN, ok := models.NormalizeBDPhone(fn)
		if !ok {
			return errors.New("from_number must be a valid Bangladeshi mobile number (e.g. 017XXXXXXXX)")
		}
		updates["from_number"] = normFN
	}

	q := pc.DB.WithContext(ctx).Model(pc.sessionModel(sess.TestMode)).
		Where("id = ? AND status <> ?", sess.ID, sessCompleted)
	if !sess.TestMode {
		q = q.Where(`NOT EXISTS (SELECT 1 FROM payment_sessions p2
			WHERE UPPER(p2.trx_id) = UPPER(?) AND p2.id <> ? AND p2.status IN ?)`,
			trxID, sess.ID, []string{sessVerifying, sessPending, sessCompleted})
	}
	res := q.Updates(updates)
	if res.Error != nil {
		if strings.Contains(strings.ToLower(res.Error.Error()), "duplicate key") {
			return errTrxUsed
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errTrxUsed
	}

	if sess.TransactionID > 0 && !sess.TestMode {
		updates := map[string]any{
			"status": models.StatusProcessing,
			"note":   "Verifying TrxID " + trxID,
		}
		if newAmount != nil {
			updates["amount"] = *newAmount
		}
		_ = pc.DB.WithContext(ctx).Model(&models.BalanceTransaction{}).
			Where("id = ? AND status IN ?", sess.TransactionID, []string{models.StatusPending, models.StatusProcessing, models.StatusFailed}).
			Updates(updates).Error
	}

	sess.TrxID = trxID
	sess.Status = sessVerifying
	sess.UpdatedAt = now
	if newAmount != nil {
		sess.Amount = *newAmount
	}
	if fn := strings.TrimSpace(fromNumber); fn != "" {
		sess.FromNumber = fn
	}

	if pc.Hub != nil {
		pc.Hub.Broadcast(sess.Token, gin.H{"type": "status", "status": sessVerifying, "trx_id": sess.TrxID})
		pc.Hub.Broadcast("ledger", gin.H{"type": "txn_updated"})
	}
	services.DispatchMerchantWebhook(pc.DB, sess.MerchantID, "payment.verifying", h2hPaymentPayload(*sess), sess.TestMode)
	go pc.verifyAndSettle(*sess)
	return nil
}
