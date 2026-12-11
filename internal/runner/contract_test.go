package runner

import (
	"errors"
	"testing"
)

func TestProcessIdentityNeverMatchesOnPIDAlone(t *testing.T) {
	base := ProcessIdentity{PID: 4242, StartTime: 987654321}
	cases := []struct {
		name string
		a, b ProcessIdentity
		want bool
	}{
		{"same instance", base, base, true},
		{"pid reused", base, ProcessIdentity{PID: 4242, StartTime: 987654999}, false},
		{"different pid", base, ProcessIdentity{PID: 4243, StartTime: 987654321}, false},
		{"unknown start time", ProcessIdentity{PID: 4242}, ProcessIdentity{PID: 4242}, false},
		{"zero pid", ProcessIdentity{StartTime: 1}, ProcessIdentity{StartTime: 1}, false},
	}
	for _, tc := range cases {
		if got := tc.a.Same(tc.b); got != tc.want {
			t.Errorf("%s: Same = %v, want %v", tc.name, got, tc.want)
		}
	}
	rec := JournalRecord{PID: 4242, ProcessStartTime: 987654321}
	if !rec.Identity().Same(base) {
		t.Error("journal identity does not round trip")
	}
}

func TestJobSpecValidate(t *testing.T) {
	ok := []JobSpec{
		{OperationID: "op", Argv: []string{"git", "status"}},
		{OperationID: "op", Argv: []string{"make test | tee log"}, Shell: true},
	}
	for _, s := range ok {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := []JobSpec{
		{Argv: []string{"git"}},
		{OperationID: "op"},
		{OperationID: "op", Argv: []string{"sh", "-c", "x"}, Shell: true},
		{OperationID: "op", Argv: []string{"cat"}, Stdin: make([]byte, MaxStdinBytes+1)},
	}
	for _, s := range bad {
		if err := s.Validate(); !errors.Is(err, ErrInvalidJobSpec) {
			t.Errorf("%+v: %v", s.Argv, err)
		}
	}
}

func TestClassifyLoss(t *testing.T) {
	want := map[DistroState]LossCause{
		DistroRunning: LossRunnerExited,
		DistroStopped: LossVMStopped,
		DistroUnknown: LossUnknown,
		"":            LossUnknown,
	}
	for state, cause := range want {
		if got := ClassifyLoss(state); got != cause {
			t.Errorf("ClassifyLoss(%q) = %d, want %d", state, got, cause)
		}
	}
}
