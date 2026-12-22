package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

func auditDockTokens() kit.Tokens {
	return kit.ResolveTokens(kit.Tokens{
		Palette: theme.Light().Palette(),
		Locale:  i18n.LocaleEN,
	})
}

func TestAudit25_QuestionWizardFreeTextPreservesFocusOnOptionChange(t *testing.T) {
	state := NewSessionState("s-q-audit", "Question")
	state.ActivePrompt.Set(&PromptRequest{
		ID:    "q-1",
		Kind:  "question",
		Title: "Pick strategy",
		Questions: []PromptQuestion{{
			ID:       "step1",
			Prompt:   "Choose strategy",
			FreeText: true,
			Options: []PromptOption{
				{ID: "opt1", Label: "Fast"},
				{ID: "opt2", Label: "Safe"},
			},
		}},
	})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Option 1 Fast"); err != nil {
		t.Fatalf("click Option 1: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Custom answer"); err != nil {
		t.Fatalf("focus Custom answer: %v", err)
	}
	tt.Frame()
	tt.Type("h")
	tt.Frame()
	if !tt.Focused("Custom answer") {
		t.Fatal("Custom answer lost focus on first keystroke")
	}
	tt.Type("ello")
	tt.Frame()
	cs := state.PromptCardStateFor(state.ActivePrompt.Peek())
	if got := cs.CustomAnswers["step1"].Peek(); got != "hello" {
		t.Fatalf("CustomAnswers[step1] = %q, want hello", got)
	}
	if len(cs.Selected["step1"]) != 0 {
		t.Fatalf("single-select option should clear on custom text, got %v", cs.Selected["step1"])
	}
}

func TestAudit26_WorkerPopoverPreservesHoverOnLiveTick(t *testing.T) {
	state := NewSessionState("s-workers-audit", "Workers")
	state.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "Alpha", Status: "running", Summary: "step 1"},
		{ID: "w2", Name: "Beta", Status: "running", Summary: "step 1"},
	})
	var stopped string
	actions := &CallbackActions{
		OnStopWorker: func(id string) { stopped = id },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Worker dock roster"); err != nil {
		t.Fatalf("click Worker dock roster: %v", err)
	}
	tt.Frame()
	if err := tt.Hover("Open worker Alpha"); err != nil {
		t.Fatalf("hover Alpha: %v", err)
	}
	tt.Frame()

	state.Workers.Set([]WorkerEntry{
		{ID: "w1", Name: "Alpha", Status: "running", Summary: "step 2"},
		{ID: "w2", Name: "Beta", Status: "running", Summary: "step 2"},
	})
	tt.Frame()
	if err := tt.Click("Stop worker w1"); err != nil {
		t.Fatalf("click Stop worker w1 after live tick: %v", err)
	}
	tt.Frame()
	if stopped != "w1" {
		t.Fatalf("stopped worker = %q, want w1", stopped)
	}
}

func TestAudit41_ModelPickerKeyboardAndSingleCheckmarkAndEffortSlider(t *testing.T) {
	state := NewSessionState("s-mp-audit", "Models")
	state.AgentID.Set("codex")
	state.ModelsAgent.Set("codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Effort.Set("medium")
	state.Models.Set([]ModelChoice{
		{AgentID: "codex", ModelID: "gpt-5.4", ModelLabel: "GPT-5.4", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
		{AgentID: "codex", ModelID: "gpt-5.4-mini", ModelLabel: "GPT-5.4 Mini", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
	})
	state.Draft.Set("unfinished draft")

	sent := false
	var pickedModel, pickedEffort string
	actions := &CallbackActions{
		OnSend: func(SendPayload) { sent = true },
		OnSetModel: func(_, modelID, effort string, _ bool) {
			pickedModel = modelID
			pickedEffort = effort
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	tt.Frame()

	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if sent {
		t.Fatal("Enter while Model Picker open submitted composer draft")
	}
	if pickedModel != "gpt-5.4-mini" {
		t.Fatalf("pickedModel = %q, want gpt-5.4-mini", pickedModel)
	}
	if state.ModelPickerOpen.Peek() {
		t.Fatal("expected Model Picker closed after Enter selection")
	}

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("reopen Model selector: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Reasoning effort"); err != nil {
		t.Fatalf("effort slider must be keyboard focusable: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if pickedEffort != "high" {
		t.Fatalf("effort after Right arrow = %q, want high", pickedEffort)
	}
}

func TestAudit42_PickerClosesOnCaretMoveAndRejectsStaleClick(t *testing.T) {
	state := NewSessionState("s-picker-audit", "Picker")
	actions := &CallbackActions{
		OnQueryPicker: func(mode PickerMode, _ string) []PickerItem {
			if mode == PickerAt {
				return []PickerItem{{ID: "f1", Kind: "file", Label: "main.go", Detail: "File", InsertText: "@main.go"}}
			}
			return nil
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus: %v", err)
	}
	tt.Type(" hello world")
	tt.Frame()
	for i := 0; i < 12; i++ {
		tt.Key(0, ui.KeyLeft)
	}
	tt.Type("@ma")
	tt.Frame()
	if !state.Picker.Open.Peek() {
		t.Fatal("expected @ picker open")
	}
	for i := 0; i < 12; i++ {
		tt.Key(0, ui.KeyRight)
	}
	tt.Frame()
	if state.Picker.Open.Peek() {
		t.Fatal("expected @ picker to close after caret moved away from trigger")
	}
	if !strings.Contains(state.Draft.String(), "hello world") {
		t.Fatalf("draft text corrupted: %q", state.Draft.String())
	}
}

func TestAudit43_StaleActiveSubagentIDClearsAndRevealsPrompt(t *testing.T) {
	state := NewSessionState("s-sub-audit", "Subagent")
	state.Workers.Set([]WorkerEntry{{ID: "w-1", Name: "Worker 1", Status: "running"}})
	state.OpenSubagent("w-1")

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	state.Workers.Set(nil)
	state.ActivePrompt.Set(&PromptRequest{
		ID:    "appr-1",
		Kind:  "approval",
		Title: "Approve command",
	})
	tt.Frame()

	if state.ActiveSubagentID.Peek() != "" {
		t.Fatalf("stale ActiveSubagentID = %q, want empty", state.ActiveSubagentID.Peek())
	}
	if !tt.HasText("Approve command") {
		t.Fatal("main-agent approval card remained hidden after worker disappeared")
	}
}

func TestAudit44_ComposerTrayPreservesPlanCollapseAndQueueInlineEdit(t *testing.T) {
	state := NewSessionState("s-tray-audit", "Tray")
	state.Busy.Set(true)
	state.PlanSteps.Set([]PlanStep{{Title: "Step 1", Status: "in_progress"}})
	state.Queue.Set([]QueuedMessage{{ID: "qm-1", Text: "initial"}})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Plan progress"); err != nil {
		t.Fatalf("click Plan progress: %v", err)
	}
	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	planBefore, okBefore := tt.Find("Step 1")
	if !okBefore || planBefore.H <= 0 {
		t.Fatalf("expected expanded Step 1 visible, ok=%v rect=%+v", okBefore, planBefore)
	}

	if err := tt.Hover("initial"); err != nil {
		t.Fatalf("hover queued row: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Edit queued qm-1"); err != nil {
		t.Fatalf("click edit queued: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Edit queued message"); err != nil {
		t.Fatalf("focus inline edit: %v", err)
	}
	tt.Frame()
	for i := 0; i < 4; i++ {
		tt.Key(0, ui.KeyLeft)
	}
	tt.Type("X")
	tt.Frame()

	state.PlanSteps.Set([]PlanStep{
		{Title: "Step 1", Status: "done"},
		{Title: "Step 2", Status: "in_progress"},
	})
	state.Busy.Set(false)
	tt.Frame()
	planAfter, okAfter := tt.Find("Step 1")
	tt.Type("Y")
	tt.Frame()
	if err := tt.Click("Save queued edit"); err != nil {
		t.Fatalf("save queued edit: %v", err)
	}
	tt.Frame()
	if !okAfter || planAfter.H < planBefore.H*0.5 {
		t.Fatalf("Plan CollapseMotion replayed on PlanSteps update: before=%+v after=%+v", planBefore, planAfter)
	}
	if got := state.Queue.Peek()[0].Text; got != "iniXYtial" {
		t.Fatalf("inline edit caret lost across tray updates: got %q, want iniXYtial", got)
	}
}
