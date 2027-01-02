package service

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	SettingKeySubsitePlatformDomainSuffixes   = "subsite_platform_domain_suffixes"
	SettingKeySubsitePlatformReservedPrefixes = "subsite_platform_reserved_prefixes"
	SettingKeySubsitePlatformPrefixMinLength  = "subsite_platform_prefix_min_length"
)

var (
	ErrSubsitePlatformDomainUnavailable = infraerrors.Conflict("SITE_PLATFORM_DOMAIN_UNAVAILABLE", "This platform domain option is no longer available")
	ErrSubsitePlatformPrefixInvalid     = infraerrors.BadRequest("SITE_PLATFORM_PREFIX_INVALID", "Choose a valid and unreserved platform domain prefix")
)

type SubsitePlatformPolicy struct {
	Suffixes         []string `json:"platform_domain_suffixes"`
	ReservedPrefixes []string `json:"platform_reserved_prefixes"`
	MinLength        int      `json:"platform_prefix_min_length"`
}

func ParseSubsitePlatformPolicy(values map[string]string) (SubsitePlatformPolicy, error) {
	suffixes, err := parseSubsitePlatformList(values[SettingKeySubsitePlatformDomainSuffixes], 50, NormalizeSubsiteDomain)
	if err != nil {
		return SubsitePlatformPolicy{}, err
	}
	reserved, err := parseSubsitePlatformList(values[SettingKeySubsitePlatformReservedPrefixes], 200, normalizeSubsitePlatformPrefix)
	if err != nil || len(reserved) == 0 {
		reserved = []string{"www", "api", "admin", "app", "mail", "support", "help", "blog", "static", "cdn", "main", "official", "sub2api", "tosky"}
	}
	minLength, err := strconv.Atoi(strings.TrimSpace(values[SettingKeySubsitePlatformPrefixMinLength]))
	if err != nil || minLength < 1 || minLength > 63 {
		minLength = 5
	}
	return SubsitePlatformPolicy{Suffixes: suffixes, ReservedPrefixes: reserved, MinLength: minLength}, nil
}

func (p SubsitePlatformPolicy) Domain(rawPrefix, rawSuffix string) (string, error) {
	suffix, err := NormalizeSubsiteDomain(rawSuffix)
	if err != nil || !slices.Contains(p.Suffixes, suffix) {
		return "", ErrSubsitePlatformDomainUnavailable
	}
	prefix, err := normalizeSubsitePlatformPrefix(rawPrefix)
	if err != nil || len(prefix) < p.MinLength || slices.Contains(p.ReservedPrefixes, prefix) {
		return "", ErrSubsitePlatformPrefixInvalid
	}
	return NormalizeSubsiteDomain(prefix + "." + suffix)
}

func normalizeSubsitePlatformPrefix(raw string) (string, error) {
	prefix := strings.ToLower(strings.TrimSpace(raw))
	if prefix == "" || len(prefix) > 63 || prefix[0] == '-' || prefix[len(prefix)-1] == '-' {
		return "", ErrSubsitePlatformPrefixInvalid
	}
	for i := range len(prefix) {
		c := prefix[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return "", ErrSubsitePlatformPrefixInvalid
		}
	}
	return prefix, nil
}

func parseSubsitePlatformList(raw string, limit int, normalize func(string) (string, error)) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return []string{}, nil
	}
	var entries []string
	if err := json.Unmarshal([]byte(raw), &entries); err != nil || entries == nil {
		return nil, ErrSubsiteInvalid
	}
	return normalizeSubsitePlatformList(entries, limit, normalize)
}

func normalizeSubsitePlatformList(entries []string, limit int, normalize func(string) (string, error)) ([]string, error) {
	if len(entries) > limit {
		return nil, ErrSubsiteInvalid
	}
	seen := make(map[string]bool, len(entries))
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		value, err := normalize(entry)
		if err != nil {
			return nil, err
		}
		if !seen[value] {
			result = append(result, value)
			seen[value] = true
		}
	}
	return result, nil
}
