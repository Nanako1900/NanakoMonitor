package machines

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
)

const (
	// AgentKeyPrefix is the fixed prefix of every generated Agent Key (data-model.md §2).
	AgentKeyPrefix = "nm_"

	maxMachineNameRunes = 50
)

// Domain errors mapped to OpenAPI HTTP status codes and error codes.
var (
	ErrMachineNotFound = errors.New("machine not found")
)

// ValidationError represents an input validation failure mapped to HTTP 400 VALIDATION_ERROR.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

// PublicMachineSummary matches components.schemas.PublicMachineSummary in openapi.yaml.
// Physically isolated from IPv4, IPv6, hostname, agent_version, key, is_public, and created_at (AC-40).
type PublicMachineSummary struct {
	ID            string                    `json:"id"`
	Name          string                    `json:"name"`
	SortOrder     int                       `json:"sort_order"`
	Online        bool                      `json:"online"`
	LastSeenAt    *string                   `json:"last_seen_at"`
	SystemInfo    *protocol.SystemInfo      `json:"system_info"`
	LatestMetrics *protocol.RealtimeMetrics `json:"latest_metrics"`
}

// PublicMachineListResponse matches components.schemas.PublicMachineListResponse.
type PublicMachineListResponse struct {
	ServerTime string                 `json:"server_time"`
	Machines   []PublicMachineSummary `json:"machines"`
}

// PublicPingTarget matches components.schemas.PublicPingTarget (excludes address and port per AC-40).
type PublicPingTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	SortOrder int    `json:"sort_order"`
}

// PublicMachineDetailResponse matches components.schemas.PublicMachineDetailResponse.
type PublicMachineDetailResponse struct {
	ServerTime  string               `json:"server_time"`
	Machine     PublicMachineSummary `json:"machine"`
	PingTargets []PublicPingTarget   `json:"ping_targets"`
}

// AdminMachine matches components.schemas.AdminMachine in openapi.yaml.
// Never contains plaintext agent_key or key_hash (AC-12).
type AdminMachine struct {
	ID             string                    `json:"id"`
	Name           string                    `json:"name"`
	IsPublic       bool                      `json:"is_public"`
	SortOrder      int                       `json:"sort_order"`
	Online         bool                      `json:"online"`
	LastSeenAt     *string                   `json:"last_seen_at"`
	AgentVersion   *string                   `json:"agent_version"`
	IPv4           *string                   `json:"ipv4"`
	IPv6           *string                   `json:"ipv6"`
	SystemInfo     *protocol.SystemInfo      `json:"system_info"`
	LatestMetrics  *protocol.RealtimeMetrics `json:"latest_metrics"`
	UpgradeCommand string                    `json:"upgrade_command"`
	CreatedAt      string                    `json:"created_at"`
	UpdatedAt      string                    `json:"updated_at"`
}

// ToPublicSummary converts an AdminMachine into a physically isolated PublicMachineSummary.
func (m AdminMachine) ToPublicSummary() PublicMachineSummary {
	return PublicMachineSummary{
		ID:            m.ID,
		Name:          m.Name,
		SortOrder:     m.SortOrder,
		Online:        m.Online,
		LastSeenAt:    cloneStringPtr(m.LastSeenAt),
		SystemInfo:    cloneSystemInfoPtr(m.SystemInfo),
		LatestMetrics: cloneRealtimeMetricsPtr(m.LatestMetrics),
	}
}

// AdminMachineListResponse matches components.schemas.AdminMachineListResponse.
type AdminMachineListResponse struct {
	ServerTime       string         `json:"server_time"`
	PanelVersion     string         `json:"panel_version"`
	UninstallCommand string         `json:"uninstall_command"`
	Machines         []AdminMachine `json:"machines"`
}

// AdminPingTarget matches components.schemas.AdminPingTarget.
type AdminPingTarget struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Address    string   `json:"address"`
	Port       *int     `json:"port"`
	Enabled    bool     `json:"enabled"`
	Scope      string   `json:"scope"`
	MachineIDs []string `json:"machine_ids"`
	SortOrder  int      `json:"sort_order"`
	CreatedAt  string   `json:"created_at"`
	UpdatedAt  string   `json:"updated_at"`
}

// AdminPingTargetListResponse matches components.schemas.AdminPingTargetListResponse.
type AdminPingTargetListResponse struct {
	Targets []AdminPingTarget `json:"targets"`
}

// AdminMachineDetailResponse matches components.schemas.AdminMachineDetailResponse.
type AdminMachineDetailResponse struct {
	ServerTime  string            `json:"server_time"`
	Machine     AdminMachine      `json:"machine"`
	PingTargets []AdminPingTarget `json:"ping_targets"`
}

// MachineKeyIssuedResponse matches components.schemas.MachineKeyIssuedResponse (AC-10, AC-12, AC-13).
type MachineKeyIssuedResponse struct {
	Machine        AdminMachine `json:"machine"`
	AgentKey       string       `json:"agent_key"`
	InstallCommand string       `json:"install_command"`
}

// GenerateUUIDv7 generates an RFC 9562 lowercase 36-character UUIDv7 string using now and crypto/rand.
func GenerateUUIDv7(now time.Time) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate uuid random bytes: %w", err)
	}
	ms := uint64(now.UTC().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)

	// Version 7 (0111xxxx)
	b[6] = (b[6] & 0x0f) | 0x70
	// Variant RFC 4122 / 9562 (10xxxxxx)
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.BigEndian.Uint32(b[0:4]),
		binary.BigEndian.Uint16(b[4:6]),
		binary.BigEndian.Uint16(b[6:8]),
		binary.BigEndian.Uint16(b[8:10]),
		b[10:16],
	), nil
}

// GenerateAgentKey generates a 256-bit random Agent Key ("nm_" + 43 base64url chars, total 46 chars)
// and its 64-character lowercase SHA-256 hex digest (data-model.md §2).
func GenerateAgentKey() (rawKey string, keyHash string, err error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", "", fmt.Errorf("generate agent key entropy: %w", err)
	}
	rawKey = AgentKeyPrefix + base64.RawURLEncoding.EncodeToString(entropy[:])
	return rawKey, HashAgentKey(rawKey), nil
}

// GenerateUnissuedKeyHash returns a random 64-character lowercase hex digest that corresponds
// to no issued key, used to tombstone machines.key_hash during deletion (data-model.md §3.3).
func GenerateUnissuedKeyHash() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate tombstone key hash: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// HashAgentKey returns lower(hex(SHA-256(rawKey))).
func HashAgentKey(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return hex.EncodeToString(sum[:])
}

// ValidateMachineName trims outer whitespace and validates 1..50 Unicode runes (AC-10).
func ValidateMachineName(raw string) (string, error) {
	return validateDisplayName(raw, "机器名称")
}

// validateDisplayName applies the shared 1..50 rune name rule; label names the field in error messages.
func validateDisplayName(raw, label string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &ValidationError{
			Field:   "name",
			Message: label + "包含无效的 UTF-8 字符",
		}
	}
	trimmed := strings.TrimSpace(raw)
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", &ValidationError{
				Field:   "name",
				Message: label + "不能包含控制字符",
			}
		}
	}
	n := utf8.RuneCountInString(trimmed)
	if n < 1 || n > maxMachineNameRunes {
		return "", &ValidationError{
			Field:   "name",
			Message: label + "长度必须在 1 到 50 个字符之间",
		}
	}
	return trimmed, nil
}

// BuildInstallCommand formats the one-time standard agent install command (agent-install.md §1, AC-10).
func BuildInstallCommand(publicURL, rawKey, releaseVersion string) string {
	serverURL := strings.TrimSuffix(publicURL, "/")
	return fmt.Sprintf(
		"curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/%s/scripts/install.sh | sh -s -- --server %s --key %s --version %s",
		releaseVersion,
		serverURL,
		rawKey,
		releaseVersion,
	)
}

// BuildUpgradeCommand formats the key-less in-place agent upgrade command (agent-install.md §1, AC-16).
func BuildUpgradeCommand(releaseVersion string) string {
	return fmt.Sprintf(
		"curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/%s/scripts/install.sh | sh -s -- --version %s",
		releaseVersion,
		releaseVersion,
	)
}

// BuildUninstallCommand formats the standard agent uninstall command (agent-install.md §1, AC-19).
func BuildUninstallCommand(releaseVersion string) string {
	return fmt.Sprintf(
		"curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/%s/scripts/uninstall.sh | sh",
		releaseVersion,
	)
}

// optionalField distinguishes omitted JSON fields from explicit JSON null in PATCH requests.
type optionalField[T any] struct {
	Set  bool
	Null bool
	Val  T
}

func (o *optionalField[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		o.Null = true
		return nil
	}
	return json.Unmarshal(trimmed, &o.Val)
}

func formatRFC3339(unixSec int64) string {
	return time.Unix(unixSec, 0).UTC().Format(time.RFC3339)
}

func formatOptionalRFC3339(unixSec *int64) *string {
	if unixSec == nil {
		return nil
	}
	s := formatRFC3339(*unixSec)
	return &s
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSystemInfoPtr(p *protocol.SystemInfo) *protocol.SystemInfo {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneRealtimeMetricsPtr(p *protocol.RealtimeMetrics) *protocol.RealtimeMetrics {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Disks != nil {
		cp.Disks = make([]protocol.DiskMountUsage, len(p.Disks))
		copy(cp.Disks, p.Disks)
	} else {
		cp.Disks = []protocol.DiskMountUsage{}
	}
	return &cp
}
