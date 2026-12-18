package runner

import (
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"
)

// MaxDistroNameLen is the maximum accepted WSL distribution name length.
const MaxDistroNameLen = 128

// ErrInvalidDistroName indicates an invalid or unsafe WSL distribution name.
var ErrInvalidDistroName = errors.New("runner: invalid WSL distro name")

// ValidateDistroName rejects empty, flag-like, path-separator, control-char,
// or overly long WSL distribution names before passing them to wsl.exe.
func ValidateDistroName(distro string) error {
	trimmed := strings.TrimSpace(distro)
	if trimmed == "" || trimmed != distro || len(distro) > MaxDistroNameLen {
		return ErrInvalidDistroName
	}
	if strings.HasPrefix(distro, "-") || strings.ContainsAny(distro, `/\`) {
		return ErrInvalidDistroName
	}
	for i := 0; i < len(distro); i++ {
		if distro[i] < 0x20 || distro[i] == 0x7f {
			return ErrInvalidDistroName
		}
	}
	return nil
}

// IsSafeToken reports whether s is a non-empty, non-flag, path-safe identifier
// token composed only of ASCII letters, digits, '.', '_', '-', and '+'.
func IsSafeToken(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == '+'
		if !ok {
			return false
		}
	}
	return true
}

// DecodeCommandOutput decodes UTF-16LE (with or without BOM) or UTF-8 (with or
// without BOM) bytes emitted by Windows or wsl.exe commands.
func DecodeCommandOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16LE(raw[2:])
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return string(raw[3:])
	}
	if looksLikeUTF16LE(raw) {
		return decodeUTF16LE(raw)
	}
	return string(raw)
}

func looksLikeUTF16LE(raw []byte) bool {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return false
	}
	n := len(raw)
	if n > 64 {
		n = 64
	}
	oddZero := 0
	evenZero := 0
	pairs := n / 2
	for i := 0; i < n; i += 2 {
		if raw[i] == 0 {
			evenZero++
		}
		if raw[i+1] == 0 {
			oddZero++
		}
	}
	return oddZero > pairs/2 && evenZero == 0
}

func decodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, 0, n)
	for i := 0; i+1 < len(raw); i += 2 {
		v := binary.LittleEndian.Uint16(raw[i : i+2])
		if v == 0 {
			continue
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}
