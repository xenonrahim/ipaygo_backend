package config

import (
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	Port               string
	DBHost             string
	DBPort             string
	DBUser             string
	DBPassword         string
	DBName             string
	DBSSLMode          string
	DatabaseURL        string
	JWTSecret          string
	CORSAllowedOrigins []string
	// TrustedProxies lists reverse-proxy IPs/CIDRs whose X-Forwarded-For header is
	// believed. Empty means no proxy is trusted and the socket address is used.
	TrustedProxies []string
	// TrustedPlatform is "cloudflare" when running behind Cloudflare.
	TrustedPlatform string
}

func Load() *Config {
	_ = godotenv.Load()

	dbHost := getEnv("DB_HOST", "localhost")
	dbPort := getEnv("DB_PORT", "5432")
	dbUser := getEnv("DB_USER", "postgres")
	dbPassword := getEnv("DB_PASSWORD", "postgres")
	dbName := getEnv("DB_NAME", "new_gateway")
	dbSSLMode := getEnv("DB_SSLMODE", "disable")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		databaseURL = fmt.Sprintf(
			"postgres://%s:%s@%s:%s/%s?sslmode=%s",
			dbUser, dbPassword, dbHost, dbPort, dbName, dbSSLMode,
		)
	}

	originsRaw := getEnv("CORS_ALLOWED_ORIGINS", "http://localhost:3000,http://127.0.0.1:3000")
	var origins []string
	for _, o := range strings.Split(originsRaw, ",") {
		trimmed := strings.TrimSpace(o)
		if trimmed != "" {
			origins = append(origins, trimmed)
		}
	}

	var proxies []string
	for _, p := range strings.Split(os.Getenv("TRUSTED_PROXIES"), ",") {
		if t := strings.TrimSpace(p); t != "" {
			proxies = append(proxies, t)
		}
	}

	return &Config{
		TrustedProxies:     proxies,
		TrustedPlatform:    strings.ToLower(strings.TrimSpace(os.Getenv("TRUSTED_PLATFORM"))),
		Port:               getEnv("PORT", "8080"),
		DBHost:             dbHost,
		DBPort:             dbPort,
		DBUser:             dbUser,
		DBPassword:         dbPassword,
		DBName:             dbName,
		DBSSLMode:          dbSSLMode,
		DatabaseURL:        databaseURL,
		JWTSecret:          loadJWTSecret(),
		CORSAllowedOrigins: origins,
	}
}

// loadJWTSecret refuses to start a release build without a strong JWT_SECRET.
// In development a fixed fallback is still allowed, with a loud warning.
func loadJWTSecret() string {
	secret := strings.TrimSpace(os.Getenv("JWT_SECRET"))
	release := strings.EqualFold(strings.TrimSpace(os.Getenv("GIN_MODE")), "release")
	weak := secret == "" || len(secret) < 32 || secret == "change-this-secret"
	if weak && release {
		log.Fatal("JWT_SECRET must be set to a random value of at least 32 characters when GIN_MODE=release")
	}
	if secret == "" {
		log.Println("WARNING: JWT_SECRET is not set — using an insecure development secret. Never run like this in production.")
		return "new-gateway-dev-secret-change-in-prod"
	}
	if weak {
		log.Println("WARNING: JWT_SECRET is weak (use at least 32 random characters).")
	}
	return secret
}

func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}
