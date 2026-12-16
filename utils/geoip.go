package utils

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// IPGeoInfo holds geographic and network metadata resolved for a public client IP.
type IPGeoInfo struct {
	IP          string `json:"ip"`
	Country     string `json:"country,omitempty"`
	CountryCode string `json:"country_code,omitempty"`
	Region      string `json:"region,omitempty"`
	City        string `json:"city,omitempty"`
	ISP         string `json:"isp,omitempty"`
}

type geoCacheEntry struct {
	info      *IPGeoInfo
	expiresAt time.Time
}

var (
	geoCacheMu sync.RWMutex
	geoCache   = make(map[string]geoCacheEntry)
	geoClient  = NewPublicOnlyHTTPClient(2500 * time.Millisecond)
)

// ExtractClientCountry reads a country code forwarded by Cloudflare or an
// upstream reverse proxy, returning "" if absent or unknown ("XX"/"T1").
func ExtractClientCountry(c *gin.Context) string {
	if c == nil {
		return ""
	}
	for _, h := range []string{"CF-IPCountry", "X-Country-Code", "X-Vercel-IP-Country"} {
		v := strings.ToUpper(strings.TrimSpace(c.GetHeader(h)))
		if len(v) == 2 && v != "XX" && v != "T1" {
			return v
		}
	}
	return ""
}

func isPublicIP(ipStr string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsMulticast() && !ip.IsUnspecified()
}

// LookupIPGeo resolves country/region/city/ISP for a public IP address, using
// an in-memory cache so repeated lookups are instant.
func LookupIPGeo(ctx context.Context, ipStr string) *IPGeoInfo {
	ip := strings.TrimSpace(ipStr)
	if !isPublicIP(ip) {
		return nil
	}

	now := time.Now()
	geoCacheMu.RLock()
	if entry, ok := geoCache[ip]; ok && now.Before(entry.expiresAt) {
		geoCacheMu.RUnlock()
		return entry.info
	}
	geoCacheMu.RUnlock()

	reqCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://ipwho.is/"+ip, nil)
	if err != nil {
		return nil
	}
	resp, err := geoClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var raw struct {
		Success     bool   `json:"success"`
		Country     string `json:"country"`
		CountryCode string `json:"country_code"`
		Region      string `json:"region"`
		City        string `json:"city"`
		Connection  struct {
			ISP string `json:"isp"`
		} `json:"connection"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil || !raw.Success {
		return nil
	}

	info := &IPGeoInfo{
		IP:          ip,
		Country:     strings.TrimSpace(raw.Country),
		CountryCode: strings.TrimSpace(raw.CountryCode),
		Region:      strings.TrimSpace(raw.Region),
		City:        strings.TrimSpace(raw.City),
		ISP:         strings.TrimSpace(raw.Connection.ISP),
	}

	geoCacheMu.Lock()
	if len(geoCache) >= 2000 {
		geoCache = make(map[string]geoCacheEntry)
	}
	geoCache[ip] = geoCacheEntry{info: info, expiresAt: now.Add(24 * time.Hour)}
	geoCacheMu.Unlock()

	return info
}
