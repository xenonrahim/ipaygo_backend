package utils

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"time"

	"backend/models"

	"gorm.io/gorm"
)

type SMTPConfig struct {
	Enabled    bool   `json:"enabled"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	FromName   string `json:"from_name"`
	FromEmail  string `json:"from_email"`
	Encryption string `json:"encryption"` // tls (STARTTLS) | ssl (implicit TLS) | none
}

func LoadSMTPConfig(ctx context.Context, db *gorm.DB) (*SMTPConfig, error) {
	if db == nil {
		return nil, errors.New("db is nil")
	}
	raw, err := models.GetPlatformSetting(ctx, db, "smtp_config", "")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return &SMTPConfig{Port: 587, Encryption: "tls"}, nil
	}
	var cfg SMTPConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, err
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.Encryption == "" {
		cfg.Encryption = "tls"
	}
	return &cfg, nil
}

func SendEmail(cfg *SMTPConfig, to, subject, htmlBody string) error {
	if cfg == nil || !cfg.Enabled {
		return errors.New("SMTP is not enabled")
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" || cfg.Port <= 0 {
		return errors.New("SMTP host and port are required")
	}
	fromEmail := strings.TrimSpace(cfg.FromEmail)
	if fromEmail == "" {
		fromEmail = strings.TrimSpace(cfg.Username)
	}
	if fromEmail == "" {
		return errors.New("SMTP from_email is required")
	}
	fromHeader := fromEmail
	if strings.TrimSpace(cfg.FromName) != "" {
		fromHeader = fmt.Sprintf("%s <%s>", strings.TrimSpace(cfg.FromName), fromEmail)
	}

	msg := strings.Builder{}
	msg.WriteString(fmt.Sprintf("From: %s\r\n", fromHeader))
	msg.WriteString(fmt.Sprintf("To: %s\r\n", to))
	msg.WriteString(fmt.Sprintf("Subject: %s\r\n", subject))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(htmlBody)

	addr := net.JoinHostPort(host, fmt.Sprintf("%d", cfg.Port))
	tlsCfg := &tls.Config{ServerName: host}

	var client *smtp.Client
	enc := strings.ToLower(strings.TrimSpace(cfg.Encryption))
	if enc == "ssl" || cfg.Port == 465 {
		dialer := &net.Dialer{Timeout: 8 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if err != nil {
			return fmt.Errorf("TLS dial failed: %w", err)
		}
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return fmt.Errorf("SMTP client init failed: %w", err)
		}
		client = c
	} else {
		conn, err := net.DialTimeout("tcp", addr, 8*time.Second)
		if err != nil {
			return fmt.Errorf("SMTP dial failed: %w", err)
		}
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return fmt.Errorf("SMTP client init failed: %w", err)
		}
		client = c
		if enc == "tls" || enc == "" {
			if ok, _ := client.Extension("STARTTLS"); ok {
				if err := client.StartTLS(tlsCfg); err != nil {
					_ = client.Close()
					return fmt.Errorf("STARTTLS failed: %w", err)
				}
			}
		}
	}
	defer client.Close()

	if strings.TrimSpace(cfg.Username) != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP auth failed: %w", err)
		}
	}

	if err := client.Mail(fromEmail); err != nil {
		return fmt.Errorf("MAIL FROM failed: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("RCPT TO failed: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("DATA failed: %w", err)
	}
	if _, err := w.Write([]byte(msg.String())); err != nil {
		_ = w.Close()
		return fmt.Errorf("write failed: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("data close failed: %w", err)
	}
	return client.Quit()
}
