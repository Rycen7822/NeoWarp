// Package livestream provides headless incremental log, terminal, process,
// and loopback HTTP telemetry engines for live OpenUI dashboards.
package livestream

import "strings"

// StripANSI removes ANSI CSI, OSC, DCS/APC, and escape sequences from s.
// Returns s directly with zero allocations when no escape bytes are present.
func StripANSI(s string) string {
	escIdx := indexEscapeStart(s)
	if escIdx < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	b.WriteString(s[:escIdx])
	n := len(s)
	for i := escIdx; i < n; {
		c := s[i]
		if c == 0x1b {
			i = skipESCSequence(s, i)
			continue
		}
		if c == 0xc2 && i+1 < n {
			if s[i+1] == 0x9b {
				i = skipCSIBody(s, i+2)
				continue
			}
			if s[i+1] == 0x9d {
				i = skipStringTerminated(s, i+2, true)
				continue
			}
		}
		start := i
		i++
		for i < n && s[i] != 0x1b && !(s[i] == 0xc2 && i+1 < n && (s[i+1] == 0x9b || s[i+1] == 0x9d)) {
			i++
		}
		b.WriteString(s[start:i])
	}
	return b.String()
}

func indexEscapeStart(s string) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0x1b {
			return i
		}
		if c == 0xc2 && i+1 < len(s) && (s[i+1] == 0x9b || s[i+1] == 0x9d) {
			return i
		}
	}
	return -1
}

func skipESCSequence(s string, pos int) int {
	n := len(s)
	if pos+1 >= n {
		return n
	}
	next := s[pos+1]
	switch next {
	case '[':
		return skipCSIBody(s, pos+2)
	case ']':
		return skipStringTerminated(s, pos+2, true)
	case 'P', 'X', '^', '_':
		return skipStringTerminated(s, pos+2, false)
	}
	i := pos + 1
	for i < n && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < n && s[i] >= 0x30 && s[i] <= 0x7e {
		return i + 1
	}
	return i
}

func skipCSIBody(s string, i int) int {
	n := len(s)
	for i < n && s[i] >= 0x30 && s[i] <= 0x3f {
		i++
	}
	for i < n && s[i] >= 0x20 && s[i] <= 0x2f {
		i++
	}
	if i < n && s[i] >= 0x40 && s[i] <= 0x7e {
		return i + 1
	}
	return i
}

func skipStringTerminated(s string, i int, allowBEL bool) int {
	n := len(s)
	for i < n {
		c := s[i]
		if allowBEL && c == 0x07 {
			return i + 1
		}
		if c == 0xc2 && i+1 < n && s[i+1] == 0x9c {
			return i + 2
		}
		if c == 0x1b && i+1 < n && s[i+1] == '\\' {
			return i + 2
		}
		i++
	}
	return n
}

// SplitProgressFrames splits raw output into ANSI-stripped progress frames and tail lines.
// Carriage-return overwrites emit each frame for parsing while keeping only the latest for tailLines.
func SplitProgressFrames(raw string) (frames []string, tailLines []string) {
	if raw == "" {
		return nil, nil
	}
	n := len(raw)
	for start := 0; start < n; {
		end := strings.IndexByte(raw[start:], '\n')
		var line string
		if end < 0 {
			line = raw[start:]
			start = n
		} else {
			line = raw[start : start+end]
			start += end + 1
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
		}
		if line == "" {
			continue
		}
		if strings.IndexByte(line, '\r') < 0 {
			cleaned := strings.TrimRight(StripANSI(line), " \t")
			if strings.TrimSpace(cleaned) != "" {
				frames = append(frames, cleaned)
				tailLines = append(tailLines, cleaned)
			}
			continue
		}
		last := ""
		for segStart := 0; segStart <= len(line); {
			rel := strings.IndexByte(line[segStart:], '\r')
			var seg string
			if rel < 0 {
				seg = line[segStart:]
				segStart = len(line) + 1
			} else {
				seg = line[segStart : segStart+rel]
				segStart += rel + 1
			}
			if seg == "" {
				continue
			}
			cleaned := strings.TrimRight(StripANSI(seg), " \t")
			if strings.TrimSpace(cleaned) != "" {
				frames = append(frames, cleaned)
				last = cleaned
			}
		}
		if last != "" {
			tailLines = append(tailLines, last)
		}
	}
	return frames, tailLines
}
