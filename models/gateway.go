package models

import (
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Aggregator stores upstream gateway aggregator connection settings.
type Aggregator struct {
	ID            int64     `gorm:"primaryKey" json:"id"`
	Name          string    `gorm:"size:80;not null" json:"name"`
	Code          string    `gorm:"size:48;not null" json:"code"`
	BaseURL       string    `gorm:"column:base_url;type:text;not null" json:"base_url"`
	MemberID      string    `gorm:"column:member_id;size:80;not null;default:''" json:"member_id"`
	SimNumber     string    `gorm:"column:sim_number;size:32;not null;default:''" json:"sim_number"`
	APIKey        string    `gorm:"column:api_key;type:text;not null;default:''" json:"api_key"`
	APISecret     string    `gorm:"column:api_secret;type:text;not null;default:''" json:"api_secret"`
	WebhookSecret     string    `gorm:"column:webhook_secret;type:text;not null;default:''" json:"webhook_secret"`
	WebhookURL        string    `gorm:"column:webhook_url;type:text;not null;default:''" json:"webhook_url"`
	WebhookEventsJSON string    `gorm:"column:webhook_events_json;type:text;not null;default:'[\"txn_success\"]'" json:"-"`
	WebhookEvents     []string  `gorm:"-" json:"webhook_events"`
	ChannelsJSON      string    `gorm:"column:channels_json;type:text;not null;default:'[\"bkash\",\"nagad\",\"rocket\"]'" json:"-"`
	Channels      []string  `gorm:"-" json:"channels"`
	Priority      string    `gorm:"size:16;not null;default:'backup'" json:"priority"`
	Active        bool      `gorm:"not null;default:true" json:"active"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (Aggregator) TableName() string { return "gateway_aggregators" }

// UpstreamErrorLog records failed upstream aggregator API calls for debugging.
type UpstreamErrorLog struct {
	ID             int64     `gorm:"primaryKey" json:"id"`
	AggregatorCode string    `gorm:"size:48;index;not null;default:''" json:"aggregator_code"`
	Action         string    `gorm:"size:64;index;not null;default:''" json:"action"`
	Method         string    `gorm:"size:12;not null;default:''" json:"method"`
	URL            string    `gorm:"type:text;not null;default:''" json:"url"`
	HTTPStatus     int       `gorm:"column:http_status;not null;default:0" json:"http_status"`
	SourceIP       string    `gorm:"column:source_ip;size:64;not null;default:''" json:"source_ip"`
	ErrorMessage   string    `gorm:"column:error_message;type:text;not null;default:''" json:"error_message"`
	RequestHeaders string    `gorm:"column:request_headers;type:text;not null;default:''" json:"request_headers"`
	RequestBody    string    `gorm:"column:request_body;type:text;not null;default:''" json:"request_body"`
	ResponseBody   string    `gorm:"column:response_body;type:text;not null;default:''" json:"response_body"`
	CreatedAt      time.Time `json:"created_at"`
}

func (UpstreamErrorLog) TableName() string { return "upstream_error_logs" }

// UpstreamWebhookLog records incoming callbacks pushed by upstream aggregators.
type UpstreamWebhookLog struct {
	ID             int64     `gorm:"primaryKey" json:"id"`
	AggregatorCode string    `gorm:"size:48;index;not null;default:''" json:"aggregator_code"`
	Event          string    `gorm:"size:48;index;not null;default:''" json:"event"`
	SignatureValid bool      `gorm:"column:signature_valid;not null;default:false" json:"signature_valid"`
	TrxID          string    `gorm:"column:trxid;size:64;index;not null;default:''" json:"trxid"`
	OrderID        string    `gorm:"column:order_id;size:64;index;not null;default:''" json:"order_id"`
	MSISDN         string    `gorm:"column:msisdn;size:32;not null;default:''" json:"msisdn"`
	Amount         float64   `gorm:"not null;default:0" json:"amount"`
	SourceIP       string    `gorm:"column:source_ip;size:64;not null;default:''" json:"source_ip"`
	Payload        string    `gorm:"type:text;not null;default:''" json:"payload"`
	CreatedAt      time.Time `json:"created_at"`
}

func (UpstreamWebhookLog) TableName() string { return "upstream_webhook_logs" }

// UpstreamHistoryEntry caches transaction history items fetched from the upstream
// aggregator panel (/api/gateway/history) or received via signed webhook, keyed by txn_id.
type UpstreamHistoryEntry struct {
	ID                int64     `gorm:"primaryKey" json:"id"`
	MFSAccountID      int64     `gorm:"column:mfs_account_id;index;not null;default:0" json:"mfs_account_id"`
	AggregatorCode    string    `gorm:"column:aggregator_code;size:48;index;not null;default:''" json:"aggregator_code"`
	UpstreamID        int64     `gorm:"column:upstream_id;not null;default:0" json:"upstream_id"`
	Operator          string    `gorm:"column:operator;size:32;not null;default:''" json:"operator"`
	AccountType       string    `gorm:"column:account_type;size:32;not null;default:''" json:"account_type"`
	MSISDN            string    `gorm:"column:msisdn;size:32;index;not null;default:''" json:"msisdn"`
	TxnID             string    `gorm:"column:txn_id;size:80;uniqueIndex:idx_uhe_txn_id;not null" json:"txn_id"`
	Direction         string    `gorm:"column:direction;size:32;not null;default:''" json:"direction"`
	TxnType           string    `gorm:"column:txn_type;size:32;not null;default:''" json:"txn_type"`
	Amount            float64   `gorm:"column:amount;not null;default:0" json:"amount"`
	Fee               float64   `gorm:"column:fee;not null;default:0" json:"fee"`
	Counterparty      string    `gorm:"column:counterparty;size:64;not null;default:''" json:"counterparty"`
	BalanceAfter      float64   `gorm:"column:balance_after;not null;default:0" json:"balance_after"`
	Source            string    `gorm:"column:source;size:48;not null;default:''" json:"source"`
	UpstreamCreatedAt int64     `gorm:"column:upstream_created_at;not null;default:0" json:"upstream_created_at"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (UpstreamHistoryEntry) TableName() string { return "upstream_history_entries" }

func (a *Aggregator) AfterFind(tx *gorm.DB) error {
	if a.ChannelsJSON != "" {
		_ = json.Unmarshal([]byte(a.ChannelsJSON), &a.Channels)
	}
	if len(a.Channels) == 0 {
		a.Channels = []string{"bkash", "nagad", "rocket"}
	}
	if a.WebhookEventsJSON != "" {
		_ = json.Unmarshal([]byte(a.WebhookEventsJSON), &a.WebhookEvents)
	}
	if len(a.WebhookEvents) == 0 {
		a.WebhookEvents = []string{"txn_success"}
	}
	return nil
}

func NormalizeCode(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}
