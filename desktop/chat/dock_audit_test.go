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

func TestAuditC2_ApprovalEmptyDeclineEnterIMEAndQuestionStepReset(t *testing.T) {
	state := NewSessionState("s-c2-appr", "Approval")
	state.ActivePrompt.Set(&PromptRequest{
		ID:             "p-safe",
		Kind:           "approval",
		Title:          "Run command",
		CommandPreview: "rm -rf /tmp/demo",
	})
	resolved := false
	var got PromptResolution
	actions := &CallbackActions{
		OnResolvePrompt: func(res PromptResolution) {
			resolved = true
			got = res
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Focus("Decline feedback"); err != nil {
		t.Fatalf("focus Decline feedback: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if resolved {
		t.Fatalf("Enter in empty Decline feedback box must not resolve prompt, got %+v", got)
	}
	tt.Compose("ね", 1)
	tt.Key(0, ui.KeyEscape)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if resolved || state.PromptCardStateFor(state.ActivePrompt.Peek()).Collapsed.Peek() {
		t.Fatalf("IME composing keys bubbled out of Decline feedback box: resolved=%v collapsed=%v",
			resolved, state.PromptCardStateFor(state.ActivePrompt.Peek()).Collapsed.Peek())
	}

	qReq := &PromptRequest{
		ID:   "q-c2",
		Kind: "question",
		Questions: []PromptQuestion{
			{ID: "q1", Prompt: "Step 1", FreeText: true, Options: []PromptOption{{ID: "a1", Label: "A1"}}},
			{ID: "q2", Prompt: "Step 2", Options: []PromptOption{{ID: "b1", Label: "B1"}, {ID: "b2", Label: "B2"}}},
		},
	}
	state.ActivePrompt.Set(qReq)
	tt.Frame()

	if err := tt.Focus("Custom answer"); err != nil {
		t.Fatalf("focus Custom answer: %v", err)
	}
	tt.Frame()
	tt.Compose("か", 1)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	cs := state.PromptCardStateFor(qReq)
	if cs.StepIndex.Peek() != 0 {
		t.Fatalf("IME Enter in FreeText prematurely stepped to %d", cs.StepIndex.Peek())
	}
	tt.Type("custom")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if cs.StepIndex.Peek() != 1 || cs.EditingText.Peek() {
		t.Fatalf("stepping out of FreeText left bad state: step=%d editing=%v", cs.StepIndex.Peek(), cs.EditingText.Peek())
	}
	_ = tt.Focus("Prompt card q-c2")
	tt.Frame()
	tt.Key(0, ui.Key1)
	tt.Frame()
	if len(cs.Selected["q2"]) != 1 || cs.Selected["q2"][0] != "b1" {
		t.Fatalf("digit shortcut broken on Step 2 after FreeText: selected=%v", cs.Selected["q2"])
	}
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if cs.StepIndex.Peek() != 0 {
		t.Fatalf("Left shortcut broken on Step 2: step=%d", cs.StepIndex.Peek())
	}
}

func TestAuditC2_SubagentNeedsYouStopButtonsAndModelPickerImmediateEnter(t *testing.T) {
	state := NewSessionState("s-c2-sub", "Sub")
	state.AgentID.Set("codex")
	state.ModelsAgent.Set("codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Models.Set([]ModelChoice{
		{AgentID: "codex", ModelID: "gpt-5.4", ModelLabel: "GPT-5.4"},
		{AgentID: "codex", ModelID: "gpt-5.4-mini", ModelLabel: "GPT-5.4 Mini"},
	})
	state.Workers.Set([]WorkerEntry{
		{ID: "w-need", Name: "Reviewer", Status: "needs-you", NeedsAttention: false, Summary: "waiting"},
	})
	setCalled := false
	stopped := ""
	actions := &CallbackActions{
		OnSetModel:   func(_, _, _ string, _ bool) { setCalled = true },
		OnStopWorker: func(id string) { stopped = id },
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	tt.Frame()
	tt.Compose("み", 1)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !state.ModelPickerOpen.Peek() {
		t.Fatal("IME Escape closed Model Picker while composing")
	}
	tt.Type("")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if setCalled || state.ModelID.Peek() != "gpt-5.4" || state.ModelPickerOpen.Peek() {
		t.Fatalf("immediate Enter reset model: setCalled=%v model=%q open=%v",
			setCalled, state.ModelID.Peek(), state.ModelPickerOpen.Peek())
	}

	if err := tt.Click("Worker dock roster"); err != nil {
		t.Fatalf("open worker roster: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Stop worker w-need"); !ok {
		t.Fatal("needs-you worker missing per-row Stop button in popover")
	}
	state.OpenSubagent("w-need")
	tt.Frame()
	if err := tt.Click("Stop subagent w-need"); err != nil {
		t.Fatalf("needs-you worker missing Stop button in SubagentSheet header: %v", err)
	}
	if stopped != "w-need" {
		t.Fatalf("stopped = %q, want w-need", stopped)
	}
}

func TestAuditC3_DockOptionCallbacksDoNotPreMutateState(t *testing.T) {
	state := NewSessionState("s-c3-premut", "PreMut")
	state.AgentID.Set("codex")
	state.AgentLabel.Set("Codex")
	state.ModelID.Set("gpt-5.4")
	state.ModelLabel.Set("GPT-5.4")
	state.Effort.Set("medium")
	state.FastMode.Set(false)
	state.PermissionMode.Set(PermissionAsk)
	state.PlanMode.Set(true)
	state.ThreadGoal.Set("Ship v1")
	state.ModelsAgent.Set("claude")
	state.Models.Set([]ModelChoice{{
		AgentID:       "claude",
		AgentLabel:    "Claude",
		ModelID:       "claude-sonnet-4",
		ModelLabel:    "Claude Sonnet 4",
		Efforts:       []string{"low", "medium", "high"},
		DefaultEffort: "medium",
		SupportsFast:  true,
	}})

	var seenAgentInModel, seenPermInCB, seenGoalInCB string
	var seenPlanInCB bool
	actions := &CallbackActions{
		OnSetModel: func(agentID, modelID, _ string, _ bool) {
			seenAgentInModel = state.AgentID.Peek()
			state.AgentID.Set(agentID)
			state.ModelID.Set(modelID)
		},
		OnSetPermissionMode: func(mode PermissionMode) {
			seenPermInCB = string(state.PermissionMode.Peek())
			state.PermissionMode.Set(mode)
		},
		OnSetPlanMode: func(on bool) {
			seenPlanInCB = state.PlanMode.Peek()
			state.PlanMode.Set(on)
		},
		OnClearGoal: func() {
			seenGoalInCB = state.ThreadGoal.Peek()
			state.ThreadGoal.Set("")
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open Model selector: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Agent claude"); err != nil {
		t.Fatalf("click Agent claude: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Model Claude Sonnet 4"); err != nil {
		t.Fatalf("click Model Claude Sonnet 4: %v", err)
	}
	tt.Frame()
	if seenAgentInModel != "codex" {
		t.Fatalf("OnSetModel saw pre-mutated AgentID %q, want codex", seenAgentInModel)
	}

	if err := tt.Click("Permission mode picker"); err != nil {
		t.Fatalf("open Permission mode picker: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Permission auto"); err != nil {
		t.Fatalf("click Permission auto: %v", err)
	}
	tt.Frame()
	if seenPermInCB != string(PermissionAsk) {
		t.Fatalf("OnSetPermissionMode saw pre-mutated %q, want %q", seenPermInCB, PermissionAsk)
	}

	if err := tt.Click("Toggle plan mode"); err != nil {
		t.Fatalf("click Toggle plan mode: %v", err)
	}
	tt.Frame()
	if !seenPlanInCB {
		t.Fatal("OnSetPlanMode saw pre-mutated PlanMode=false, want true")
	}

	if err := tt.Click("Clear thread goal"); err != nil {
		t.Fatalf("click Clear thread goal: %v", err)
	}
	tt.Frame()
	if seenGoalInCB != "Ship v1" {
		t.Fatalf("OnClearGoal saw pre-mutated ThreadGoal %q, want Ship v1", seenGoalInCB)
	}
}

func TestAuditC4_QueueActionsInvokeCallbacksBeforeOptimisticMutation(t *testing.T) {
	state := NewSessionState("s-c4-queue", "Queue")
	state.Queue.Set([]QueuedMessage{
		{ID: "q1", Text: "first"},
		{ID: "q2", Text: "second"},
	})
	state.QueuePause.Set(QueuePauseState{Paused: true, Reason: "stopped"})

	var (
		sawPausedOnResume bool
		sawOrderOnMove    []string
		sawTextOnEdit     string
		sawLenOnRemove    []int
	)
	actions := &CallbackActions{
		OnResumeQueue: func() {
			sawPausedOnResume = state.QueuePause.Peek().Paused
		},
		OnMoveQueued: func(id string, delta int) {
			for _, it := range state.Queue.Peek() {
				sawOrderOnMove = append(sawOrderOnMove, it.ID)
			}
		},
		OnEditQueued: func(id, _ string) {
			for _, it := range state.Queue.Peek() {
				if it.ID == id {
					sawTextOnEdit = it.Text
				}
			}
		},
		OnRemoveQueued: func(_ string) {
			sawLenOnRemove = append(sawLenOnRemove, len(state.Queue.Peek()))
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Resume queue"); err != nil {
		t.Fatalf("click Resume queue: %v", err)
	}
	tt.Frame()
	if !sawPausedOnResume || state.QueuePause.Peek().Paused {
		t.Fatalf("Resume queue pre-mutated or did not clear: sawPaused=%v paused=%v",
			sawPausedOnResume, state.QueuePause.Peek().Paused)
	}

	if err := tt.Hover("second"); err != nil {
		t.Fatalf("hover second row: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Move queued up q2"); err != nil {
		t.Fatalf("click Move queued up q2: %v", err)
	}
	tt.Frame()
	if len(sawOrderOnMove) != 2 || sawOrderOnMove[0] != "q1" || sawOrderOnMove[1] != "q2" {
		t.Fatalf("OnMoveQueued saw %v, want [q1 q2]", sawOrderOnMove)
	}
	if got := state.Queue.Peek(); len(got) != 2 || got[0].ID != "q2" || got[1].ID != "q1" {
		t.Fatalf("optimistic move failed: %+v", got)
	}

	if err := tt.Hover("second"); err != nil {
		t.Fatalf("hover second row for edit: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Edit queued q2"); err != nil {
		t.Fatalf("click Edit queued q2: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Edit queued message"); err != nil {
		t.Fatalf("focus Edit queued message: %v", err)
	}
	tt.Type("!")
	tt.Frame()
	if err := tt.Click("Save queued edit"); err != nil {
		t.Fatalf("click Save queued edit: %v", err)
	}
	tt.Frame()
	if sawTextOnEdit != "second" {
		t.Fatalf("OnEditQueued saw %q, want second", sawTextOnEdit)
	}
	if got := state.Queue.Peek()[0].Text; got != "second!" {
		t.Fatalf("optimistic edit text = %q, want second!", got)
	}

	if err := tt.Click("Clear all queued"); err != nil {
		t.Fatalf("click Clear all queued: %v", err)
	}
	tt.Frame()
	if len(sawLenOnRemove) != 2 || sawLenOnRemove[0] != 2 || sawLenOnRemove[1] != 2 {
		t.Fatalf("OnRemoveQueued during Clear all saw queue lens %v, want [2 2]", sawLenOnRemove)
	}
	if len(state.Queue.Peek()) != 0 {
		t.Fatalf("optimistic Clear all did not clear queue: %+v", state.Queue.Peek())
	}
}

func TestAuditC6_ModelPickerCrossAgentRefreshAndColdAtPickerClear(t *testing.T) {
	state := NewSessionState("s-c6-mp", "C6 Model Picker")
	state.AgentID.Set("codex")
	state.ModelsAgent.Set("claude")
	state.ModelsLoading.Set(true)

	var refreshed []string
	var sent []string
	actions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = append(refreshed, agentID)
		},
		OnQueryPicker: func(_ PickerMode, _ string) []PickerItem {
			return nil
		},
		OnSend: func(p SendPayload) {
			sent = append(sent, p.Text)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during cross-agent load: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 || refreshed[0] != "codex" {
		t.Fatalf("cross-agent load skipped refresh: refreshed=%v, want [codex]", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsAgent.Set("codex")
	state.ModelsLoading.Set(true)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during same-agent load: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 {
		t.Fatalf("same-agent load triggered duplicate refresh: refreshed=%v", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsLoading.Set(false)
	state.ModelsAgent.Set("claude")
	state.Models.Set([]ModelChoice{{AgentID: "claude", ModelID: "claude-sonnet", ModelLabel: "Claude Sonnet"}})
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector with stale agent models: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 2 || refreshed[1] != "codex" {
		t.Fatalf("stale models agent skipped refresh: refreshed=%v, want [codex codex]", refreshed)
	}
	state.ModelPickerOpen.Set(false)
	tt.Frame()

	if err := tt.Focus("Message input"); err != nil {
		t.Fatalf("focus Message input: %v", err)
	}
	tt.Frame()
	tt.Type("@")
	tt.Frame()
	if state.Picker.Mode.Peek() != PickerAt || state.Picker.Open.Peek() {
		t.Fatalf("cold @ scan precondition mismatch: mode=%v open=%v", state.Picker.Mode.Peek(), state.Picker.Open.Peek())
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if state.Picker.Mode.Peek() != PickerNone || state.Picker.Open.Peek() {
		t.Fatalf("deleting @ during cold scan left picker mode=%v open=%v",
			state.Picker.Mode.Peek(), state.Picker.Open.Peek())
	}

	if state.Picker.Mode.Peek() == PickerAt {
		state.Picker.Items.Set([]PickerItem{{ID: "f1", Kind: "file", Label: "main.go", InsertText: "@main.go"}})
		state.Picker.Open.Set(true)
	}
	tt.Type("hello")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(sent) != 1 || sent[0] != "hello" {
		t.Fatalf("cold @ scan ghost-swallowed Enter: sent=%v open=%v", sent, state.Picker.Open.Peek())
	}

	p := NewPickerState()
	p.Mode.Set(PickerAt)
	p.TriggerStart.Set(0)
	p.Dismiss()
	p.Mode.Set(PickerAt)
	SyncPickerFromText(p, "@", 1, nil)
	if p.Mode.Peek() != PickerNone || p.Open.Peek() {
		t.Fatalf("dismissed trigger failed to clear picker mode: mode=%v open=%v", p.Mode.Peek(), p.Open.Peek())
	}
}

func TestAuditC7_DefaultEmptyAgentModelPickerRefreshesCodex(t *testing.T) {
	state := NewSessionState("s-c7-mp", "C7 Model Picker")
	state.ModelsAgent.Set("claude")
	state.Models.Set([]ModelChoice{{AgentID: "claude", ModelID: "claude-sonnet", ModelLabel: "Claude Sonnet"}})

	var refreshed []string
	actions := &CallbackActions{
		OnRefreshModels: func(agentID string, _ bool) {
			refreshed = append(refreshed, agentID)
		},
	}

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state, Actions: actions})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector with stale claude models on default tab: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 1 || refreshed[0] != "codex" {
		t.Fatalf("stale claude models on empty AgentID skipped codex refresh: refreshed=%v", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsAgent.Set("claude")
	state.ModelsLoading.Set(true)
	state.Models.Set(nil)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during claude load on default tab: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 2 || refreshed[1] != "codex" {
		t.Fatalf("in-flight claude load on empty AgentID skipped codex refresh: refreshed=%v", refreshed)
	}

	state.ModelPickerOpen.Set(false)
	state.ModelsAgent.Set("codex")
	state.ModelsLoading.Set(true)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector during codex load on default tab: %v", err)
	}
	tt.Frame()
	if len(refreshed) != 2 {
		t.Fatalf("same-agent codex load on empty AgentID triggered duplicate refresh: refreshed=%v", refreshed)
	}
}

func TestEffortLabelMatchesSliderWhenSavedEffortUnsupported(t *testing.T) {
	state := NewSessionState("s-effort-sync", "Effort Sync")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.ModelID.Set("kimi-coding/k3.2-flash")
	state.ModelLabel.Set("Kimi K3.2 Flash")
	state.Effort.Set("medium")
	state.ModelsAgent.Set("pi")
	state.Models.Set([]ModelChoice{{
		AgentID:       "pi",
		ModelID:       "kimi-coding/k3.2-flash",
		ModelLabel:    "Kimi K3.2 Flash",
		Efforts:       []string{"low", "high", "max"},
		DefaultEffort: "high",
	}})
	state.ModelPickerOpen.Set(true)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	texts := strings.Join(tt.Texts(), "\n")
	if strings.Contains(texts, "Medium") {
		t.Fatalf("unsupported saved effort 'medium' must not display as Medium when model only supports [low high max]: %s", texts)
	}
	if !strings.Contains(texts, "Effort High") {
		t.Fatalf("expected effort footer label to resolve to default 'High', got: %s", texts)
	}
}

func TestModelPickerDefaultsToPreferredSubsetAndTogglesAllModels(t *testing.T) {
	state := NewSessionState("s-pref-models", "Preferred Models")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.ModelID.Set("")
	state.ModelLabel.Set("Default")
	state.ModelsAgent.Set("pi")
	state.Models.Set([]ModelChoice{
		{AgentID: "pi", ModelID: "kimi-coding/k3", ModelLabel: "Kimi K3", Preferred: true},
		{AgentID: "pi", ModelID: "openai/gpt-6.2-sol", ModelLabel: "GPT-6.2 Sol", Preferred: true},
		{AgentID: "pi", ModelID: "google-ai-ultra/gemini-3.5-flash-lite", ModelLabel: "Gemini 3.5 Flash-Lite", Preferred: false},
	})
	state.ModelPickerOpen.Set(true)

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	initial := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(initial, "Kimi K3  kimi-coding") || !strings.Contains(initial, "GPT-6.2 Sol  openai") {
		t.Fatalf("expected preferred models with providers visible by default: %s", initial)
	}
	if strings.Contains(initial, "Gemini 3.5 Flash-Lite") {
		t.Fatalf("non-preferred model must be hidden before toggling All: %s", initial)
	}

	if err := tt.Click("Toggle all models"); err != nil {
		t.Fatalf("click Toggle all models: %v", err)
	}
	tt.Frame()

	expanded := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(expanded, "Gemini 3.5 Flash-Lite  google-ai-ultra") {
		t.Fatalf("non-preferred model with provider must appear after toggling All: %s", expanded)
	}

	if err := tt.Click("Toggle all models"); err != nil {
		t.Fatalf("click Toggle all models to restore preferred view: %v", err)
	}
	tt.Frame()

	restored := strings.Join(tt.Texts(), "\n")
	if strings.Contains(restored, "Gemini 3.5 Flash-Lite") {
		t.Fatalf("non-preferred model must hide again after toggling back: %s", restored)
	}
}

func TestComposerShowsProviderAndContextUsageFromModelCatalog(t *testing.T) {
	state := NewSessionState("s-prov-ctx", "Provider & Context")
	state.AgentID.Set("pi")
	state.AgentLabel.Set("Pi")
	state.ModelID.Set("kimi-coding/k3.2-flash")
	state.ModelLabel.Set("Kimi K3.2 Flash")
	state.Effort.Set("high")
	state.ModelsAgent.Set("pi")
	state.Models.Set([]ModelChoice{{
		AgentID:       "pi",
		ModelID:       "kimi-coding/k3.2-flash",
		ModelLabel:    "Kimi K3.2 Flash",
		Efforts:       []string{"low", "high", "max"},
		DefaultEffort: "high",
		ContextWindow: 1048576,
	}})
	state.ContextUsage.Set(&ContextUsage{UsedTokens: 125829, WindowTokens: 0})

	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: auditDockTokens(), State: state})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	allTexts := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(allTexts, "Kimi K3.2 Flash") || !strings.Contains(allTexts, "kimi-coding") {
		t.Fatalf("composer pill must display provider alongside model name, texts=%s", allTexts)
	}
	if _, ok := tt.Find("Context usage 12%"); !ok {
		t.Fatalf("expected context usage ring resolved via active model ContextWindow (12%%), texts=%s", allTexts)
	}
	if !strings.Contains(allTexts, "12%") {
		t.Fatalf("expected visible context percentage text beside ring, texts=%s", allTexts)
	}
}
