package service

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/bots"
)

const (
	AGUICredentialID          = "agui-endpoint"
	AGUIEndpointOverrideKey   = "agui"
	AGUIAuthHeaderOverrideKey = "agui_auth_header"
)

func ValidateAGUIEndpoint(raw string) error {
	clean := strings.TrimSpace(raw)
	parsed, err := url.Parse(clean)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
		return fmt.Errorf("%w: valid http(s) AG-UI endpoint URL is required", ErrInvalidArgument)
	}
	if parsed.User != nil {
		return fmt.Errorf("%w: credentials in AG-UI endpoint URL are forbidden", ErrInvalidArgument)
	}
	return nil
}

func validateAGUIOverrides(agent string, overrides map[string]string) error {
	for k := range overrides {
		low := strings.ToLower(strings.TrimSpace(k))
		if low == "agui_auth_token" || low == "agui_token" {
			return fmt.Errorf("%w: AG-UI auth token must not be stored in cli_home_overrides", ErrInvalidArgument)
		}
	}
	endpoint := strings.TrimSpace(overrides[AGUIEndpointOverrideKey])
	if strings.EqualFold(strings.TrimSpace(agent), "agui") {
		if endpoint == "" {
			endpoint = strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL"))
		}
		if err := ValidateAGUIEndpoint(endpoint); err != nil {
			return err
		}
	} else if endpoint != "" {
		if err := ValidateAGUIEndpoint(endpoint); err != nil {
			return err
		}
	}
	if hdr := strings.TrimSpace(overrides[AGUIAuthHeaderOverrideKey]); hdr != "" {
		if strings.ContainsAny(hdr, "\r\n:\x00 ") {
			return fmt.Errorf("%w: invalid AG-UI auth header name", ErrInvalidArgument)
		}
	}
	return nil
}

func mergeOverridesForValidation(prev, next map[string]string, replace bool) map[string]string {
	merged := make(map[string]string, len(prev)+len(next))
	if !replace {
		for k, v := range prev {
			merged[k] = v
		}
	}
	for k, v := range next {
		clean := strings.TrimSpace(v)
		if clean == "" {
			delete(merged, k)
		} else {
			merged[k] = clean
		}
	}
	return merged
}

func effectiveAGUIAuthHeader(overrides map[string]string) string {
	if hdr := strings.TrimSpace(overrides[AGUIAuthHeaderOverrideKey]); hdr != "" {
		return hdr
	}
	return defaultAuthHeaderKey
}

func (s *Service) saveAGUICredential(botFolder, endpoint, authHeader, token string) error {
	cleanEndpoint := strings.TrimSpace(endpoint)
	cleanToken := strings.TrimSpace(token)
	if cleanToken == "" {
		return nil
	}
	if err := ValidateAGUIEndpoint(cleanEndpoint); err != nil {
		return err
	}
	if s.credStore == nil {
		return fmt.Errorf("%w: credential store unavailable", ErrInvalidArgument)
	}
	hdr := strings.TrimSpace(authHeader)
	if hdr == "" {
		hdr = defaultAuthHeaderKey
	}
	return s.credStore.PutHeaders(botFolder, AGUICredentialID, cleanEndpoint, map[string]string{
		hdr: cleanToken,
	})
}

func (s *Service) deleteAGUICredential(botFolder string) {
	if s.credStore == nil || strings.TrimSpace(botFolder) == "" {
		return
	}
	_ = s.credStore.ForceDelete(botFolder, AGUICredentialID)
}

func (s *Service) AGUIHasAuthToken(bot bots.Bot) bool {
	if s == nil || s.credStore == nil || strings.TrimSpace(bot.Folder) == "" {
		return false
	}
	endpoint := strings.TrimSpace(bot.CLIHomeOverrides[AGUIEndpointOverrideKey])
	if endpoint == "" {
		return false
	}
	entry, err := s.credStore.GetHeaders(bot.Folder, AGUICredentialID, endpoint)
	return err == nil && entry != nil && len(entry.Headers) > 0
}

func (s *Service) ResolveAGUICredentials(bot bots.Bot) (endpoint, authHeader, authToken string) {
	endpoint = strings.TrimSpace(bot.CLIHomeOverrides[AGUIEndpointOverrideKey])
	authHeader = strings.TrimSpace(bot.CLIHomeOverrides[AGUIAuthHeaderOverrideKey])
	if s == nil || s.credStore == nil || strings.TrimSpace(bot.Folder) == "" || endpoint == "" {
		return endpoint, authHeader, ""
	}
	entry, err := s.credStore.GetHeaders(bot.Folder, AGUICredentialID, endpoint)
	if err != nil || entry == nil || len(entry.Headers) == 0 {
		return endpoint, authHeader, ""
	}
	if authHeader != "" {
		if tok := strings.TrimSpace(entry.Headers[authHeader]); tok != "" {
			return endpoint, authHeader, tok
		}
	}
	for k, v := range entry.Headers {
		if tok := strings.TrimSpace(v); tok != "" {
			if authHeader == "" {
				authHeader = strings.TrimSpace(k)
			}
			return endpoint, authHeader, tok
		}
	}
	return endpoint, authHeader, ""
}
