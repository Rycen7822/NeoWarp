package adapters

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExtractToolInputAndOutputDiffAcrossHarnesses(t *testing.T) {
	t.Run("AntigravityACP_EditAndWrite", func(t *testing.T) {
		fp, patch, add, rem := ExtractToolInputDiff("default_api:edit_file", "", json.RawMessage(
			`{"Path":"D:/repo/.work/note.md","Target":"old line","Replacement":"new line\nextra"}`,
		))
		if fp != "D:/repo/.work/note.md" || add != 2 || rem != 1 || !strings.Contains(patch, "-old line") || !strings.Contains(patch, "+extra") {
			t.Fatalf("antigravity edit_file = (%q, +%d/-%d, %q)", fp, add, rem, patch)
		}

		fp2, patch2, add2, rem2 := ExtractToolInputDiff("default_api:write_file", "", json.RawMessage(
			`{"Path":"D:/repo/AGENTS.md","Content":"line1\nline2\n"}`,
		))
		if fp2 != "D:/repo/AGENTS.md" || add2 != 2 || rem2 != 0 || !strings.Contains(patch2, "+line1") {
			t.Fatalf("antigravity write_file = (%q, +%d/-%d, %q)", fp2, add2, rem2, patch2)
		}

		fp3, patch3, add3, rem3 := ExtractToolInputDiff("replace_file_content", "", json.RawMessage(
			`{"TargetFile":"notes.txt","TargetContent":"a","ReplacementContent":"b"}`,
		))
		if fp3 != "notes.txt" || add3 != 1 || rem3 != 1 || !strings.Contains(patch3, "-a") || !strings.Contains(patch3, "+b") {
			t.Fatalf("replace_file_content = (%q, +%d/-%d, %q)", fp3, add3, rem3, patch3)
		}
	})

	t.Run("ClaudeCode_EditAndStructuredPatch", func(t *testing.T) {
		fp, patch, add, rem := ExtractToolInputDiff("Edit", "", json.RawMessage(
			`{"file_path":"scratch/a.go","old_string":"v := 1","new_string":"v := 2"}`,
		))
		if fp != "scratch/a.go" || add != 1 || rem != 1 || !strings.Contains(patch, "+v := 2") {
			t.Fatalf("claude Edit input = (%q, +%d/-%d, %q)", fp, add, rem, patch)
		}

		outFP, outPatch, outAdd, outRem := ExtractToolOutputDiff("", json.RawMessage(
			`{"filePath":"scratch/a.go","structuredPatch":[{"oldStart":10,"oldLines":2,"newStart":10,"newLines":3,`+
				`"lines":[" ctx","-v := 1","+v := 2","+v := 3"]}]}`,
		))
		if outFP != "scratch/a.go" || outAdd != 2 || outRem != 1 || !strings.Contains(outPatch, "@@ -10,2 +10,3 @@") {
			t.Fatalf("claude structuredPatch = (%q, +%d/-%d, %q)", outFP, outAdd, outRem, outPatch)
		}
	})

	t.Run("Pi_LineNumberedDiffAndMetisWriteDiff", func(t *testing.T) {
		_, patch, add, rem := ExtractToolOutputDiff("a.ts", json.RawMessage(
			`{"details":{"firstChangedLine":4,"diff":" 3 keep\n-4 oldVal\n+4 newVal\n"}}`,
		))
		if add != 1 || rem != 1 || !strings.Contains(patch, "-oldVal") || !strings.Contains(patch, "+newVal") || strings.Contains(patch, "-4 oldVal") {
			t.Fatalf("pi line-numbered diff = (+%d/-%d, %q)", add, rem, patch)
		}

		_, wPatch, wAdd, wRem := ExtractToolOutputDiff("b.ts", json.RawMessage(
			`{"details":{"metisWriteDiff":{"kind":"add","added":2,"removed":0,"rows":[`+
				`{"kind":"add","content":"export const x = 1;"},{"kind":"add","content":"export const y = 2;"}]}}}`,
		))
		if wAdd != 2 || wRem != 0 || !strings.Contains(wPatch, "+export const x = 1;") {
			t.Fatalf("pi metisWriteDiff = (+%d/-%d, %q)", wAdd, wRem, wPatch)
		}
	})

	t.Run("Codex_ApplyPatchAndReadFastBailout", func(t *testing.T) {
		_, patch, add, rem := ExtractToolInputDiff("apply_patch", "", json.RawMessage(
			`{"input":"*** Begin Patch\n*** Update File: .work/temp.txt\n@@\n-old\n+new\n*** End Patch"}`,
		))
		if add != 1 || rem != 1 || !strings.Contains(patch, "*** Update File: .work/temp.txt") {
			t.Fatalf("codex apply_patch = (+%d/-%d, %q)", add, rem, patch)
		}

		_, readPatch, rAdd, rRem := ExtractToolInputDiff("read_file", "a.go", json.RawMessage(`{"path":"a.go","start":1,"end":50}`))
		if readPatch != "" || rAdd != 0 || rRem != 0 {
			t.Fatalf("read_file should not emit diff: (%q, +%d/-%d)", readPatch, rAdd, rRem)
		}
	})

	t.Run("PreservesTrailingBlankContextLine", func(t *testing.T) {
		rawPatch := "--- a/engine.go\n+++ b/engine.go\n@@ -1,3 +1,3 @@\n-old\n+new\n }\n "
		_, inPatch, _, _ := ExtractToolInputDiffMap("apply_patch", "engine.go", map[string]any{"patch": rawPatch})
		if inPatch != rawPatch {
			t.Fatalf("ExtractToolInputDiffMap stripped trailing blank context line: got %q, want %q", inPatch, rawPatch)
		}
		_, outPatch, _, _ := ExtractToolOutputDiffMap("engine.go", map[string]any{"diff_patch": rawPatch})
		if outPatch != rawPatch {
			t.Fatalf("ExtractToolOutputDiffMap stripped trailing blank context line: got %q, want %q", outPatch, rawPatch)
		}
	})
}
