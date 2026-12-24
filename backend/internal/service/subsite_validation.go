package service

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/util/textsanitize"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"golang.org/x/net/idna"
)

func (s *Subsite) NormalizeBrand() error {
	s.SiteName = textsanitize.PlainText(s.SiteName)
	s.SiteSubtitle = textsanitize.PlainText(s.SiteSubtitle)
	s.FooterText = textsanitize.PlainText(s.FooterText)
	if s.SiteName == "" || utf8.RuneCountInString(s.SiteName) > 100 || utf8.RuneCountInString(s.SiteSubtitle) > 200 || utf8.RuneCountInString(s.FooterText) > 500 {
		return ErrSubsiteInvalid
	}
	var err error
	if s.LogoURL, err = SanitizeSubsiteBrandURL(s.LogoURL, true); err != nil {
		return err
	}
	s.ContactURL, err = SanitizeSubsiteBrandURL(s.ContactURL, false)
	return err
}

func NormalizeSubsiteDomain(raw string) (string, error) {
	if hasUnsafeSubsiteChars(raw) {
		return "", ErrSubsiteInvalid
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ErrSubsiteInvalid
	}
	if strings.ContainsAny(trimmed, " \t:/?#@*\\[]%") {
		return "", ErrSubsiteInvalid
	}
	// Reject trailing or leading dots after allowing a single DNS FQDN trailing dot.
	trimmed = strings.TrimSuffix(trimmed, ".")
	if trimmed == "" || strings.HasPrefix(trimmed, ".") || strings.HasSuffix(trimmed, ".") || strings.Contains(trimmed, "..") {
		return "", ErrSubsiteInvalid
	}

	ascii, err := idna.Lookup.ToASCII(trimmed)
	if err != nil {
		return "", ErrSubsiteInvalid
	}
	ascii = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(ascii), "."))
	if ascii == "" || len(ascii) > 253 {
		return "", ErrSubsiteInvalid
	}

	if ascii == "localhost" ||
		strings.HasSuffix(ascii, ".localhost") ||
		strings.HasSuffix(ascii, ".local") ||
		strings.HasSuffix(ascii, ".internal") ||
		strings.HasSuffix(ascii, ".invalid") ||
		strings.HasSuffix(ascii, ".arpa") {
		return "", ErrSubsiteInvalid
	}

	labels := strings.Split(ascii, ".")
	if len(labels) < 2 {
		return "", ErrSubsiteInvalid
	}
	// TLD must not be all-numeric (blocks 127.1, 10.0.0.1, etc.) and must be >= 2 chars.
	tld := labels[len(labels)-1]
	if len(tld) < 2 || strings.Trim(tld, "0123456789") == "" || looksLikeNonCanonicalIPv4(ascii) {
		return "", ErrSubsiteInvalid
	}

	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return "", ErrSubsiteInvalid
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrSubsiteInvalid
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return "", ErrSubsiteInvalid
			}
		}
	}

	return ascii, nil
}

func SanitizeSubsiteBrandURL(raw string, imageOnly bool) (string, error) {
	if hasUnsafeSubsiteChars(raw) {
		return "", ErrSubsiteInvalid
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 512 || strings.ContainsAny(trimmed, " \t\\") {
		return "", ErrSubsiteInvalid
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return "", ErrSubsiteInvalid
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return "", ErrSubsiteInvalid
	}
	if hasUnsafeSubsiteChars(parsed.Path) || hasUnsafeSubsiteChars(parsed.RawQuery) || hasUnsafeSubsiteChars(parsed.Fragment) {
		return "", ErrSubsiteInvalid
	}
	if parsed.RawQuery != "" {
		unescapedQuery, unescErr := url.QueryUnescape(parsed.RawQuery)
		if unescErr != nil || hasUnsafeSubsiteChars(unescapedQuery) {
			return "", ErrSubsiteInvalid
		}
	}
	if _, err := NormalizeSubsiteDomain(parsed.Hostname()); err != nil {
		return "", ErrSubsiteInvalid
	}
	if _, err := urlvalidator.ValidateHTTPSURL(trimmed, urlvalidator.ValidationOptions{AllowPrivate: false}); err != nil {
		return "", ErrSubsiteInvalid
	}

	lowerFull := strings.ToLower(trimmed)
	if strings.Contains(lowerFull, "image/svg") || strings.Contains(strings.ToLower(parsed.Path), "image/svg") {
		return "", ErrSubsiteInvalid
	}
	for _, seg := range strings.Split(parsed.Path, "/") {
		if semi := strings.IndexByte(seg, ';'); semi >= 0 {
			seg = seg[:semi]
		}
		segLower := strings.ToLower(strings.TrimSpace(seg))
		if strings.HasSuffix(segLower, ".svg") || strings.HasSuffix(segLower, ".svgz") {
			return "", ErrSubsiteInvalid
		}
	}
	for k, vals := range parsed.Query() {
		if hasUnsafeSubsiteChars(k) {
			return "", ErrSubsiteInvalid
		}
		for _, v := range vals {
			if hasUnsafeSubsiteChars(v) {
				return "", ErrSubsiteInvalid
			}
			if imageOnly {
				// Reject SVG even if disguised inside query parameters (e.g. ?format=svg).
				lv := strings.ToLower(strings.TrimSpace(v))
				if lv == "svg" || lv == "svgz" || strings.Contains(lv, "image/svg") || strings.HasSuffix(lv, ".svg") || strings.HasSuffix(lv, ".svgz") {
					return "", ErrSubsiteInvalid
				}
			}
		}
	}

	return trimmed, nil
}

func hasUnsafeSubsiteChars(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return true
		}
	}
	return false
}

func looksLikeNonCanonicalIPv4(host string) bool {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		if strings.HasPrefix(p, "0x") || strings.HasPrefix(p, "0X") {
			if len(p) <= 2 || strings.Trim(p[2:], "0123456789abcdefABCDEF") != "" {
				return false
			}
			continue
		}
		if strings.Trim(p, "0123456789") != "" {
			return false
		}
	}
	return true
}
