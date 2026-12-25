package smartdisk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSelfTestFailed(t *testing.T) {
	cases := []struct {
		name      string
		status    string
		remaining int64
		want      bool
	}{
		{"completed without error", "Completed without error", 0, false},
		{"completed successfully", "Completed successfully", 0, false},
		{"completed read failure", "Completed: read failure", 0, true},
		{"completed read element failure", "The previous self-test completed having the read element of the test failed.", 0, true},
		{"not supported", "Self-test not supported", 0, false},
		{"aborted", "Aborted by host", 0, false},
		{"empty status", "", 0, false},
		{"still running", "Completed: read failure", 60, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := selfTestFailed(tc.status, tc.remaining); got != tc.want {
				t.Fatalf("selfTestFailed(%q, %d) = %v, want %v", tc.status, tc.remaining, got, tc.want)
			}
		})
	}
}

func TestSummarizeSMARTSmartStatus(t *testing.T) {
	cases := []struct {
		name   string
		status *smartStatus
		want   bool
	}{
		{"absent verdict is not a failure", nil, true},
		{"failed verdict", &smartStatus{Passed: false}, false},
		{"passed verdict", &smartStatus{Passed: true}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := summarizeSMART("/dev/sda", &smartctlResponse{SmartStatus: tc.status})
			if info.SmartPassed != tc.want {
				t.Fatalf("SmartPassed = %v, want %v", info.SmartPassed, tc.want)
			}
		})
	}
}

func TestExtractSelfTestsATACurrentFailure(t *testing.T) {
	resp := &smartctlResponse{ATASMARTData: &ataSmartData{}}
	resp.ATASMARTData.SelfTest.Status.String = "Completed: read failure"
	resp.ATASMARTData.SelfTest.Status.RemainingPercent = 0

	tests := extractSelfTests(resp)
	if len(tests) != 1 {
		t.Fatalf("got %d self-test entries, want 1", len(tests))
	}
	if tests[0].Passed {
		t.Fatalf("completed read failure marked as passed: %+v", tests[0])
	}
}

func TestExtractSelfTestsATACurrentSuccess(t *testing.T) {
	resp := &smartctlResponse{ATASMARTData: &ataSmartData{}}
	resp.ATASMARTData.SelfTest.Status.String = "Completed without error"
	resp.ATASMARTData.SelfTest.Status.RemainingPercent = 0

	tests := extractSelfTests(resp)
	if len(tests) != 1 {
		t.Fatalf("got %d self-test entries, want 1", len(tests))
	}
	if !tests[0].Passed {
		t.Fatalf("successful self-test marked as failed: %+v", tests[0])
	}
}

func TestNVMeSelfTestLog(t *testing.T) {
	var resp smartctlResponse
	err := json.Unmarshal([]byte(`{"nvme_self_test_log":{"current_self_test_operation":{"value":1,"string":"Short self-test in progress"},"current_self_test_completion_percent":30,"table":[{"self_test_code":{"value":2,"string":"Extended"},"self_test_result":{"value":7,"string":"Completed: failed segments"},"power_on_hours":12}]}}`), &resp)
	if err != nil {
		t.Fatal(err)
	}
	tests := extractSelfTests(&resp)
	if len(tests) != 2 || tests[0].RemainingPercent != 70 || tests[1].Passed || tests[1].LifetimeHours != 12 {
		t.Fatalf("unexpected self-tests: %+v", tests)
	}
}

func TestBadblocksProgressSplitsOnBackspace(t *testing.T) {
	job := &forceReallocJob{}
	lb := &lineBuffer{job: job}
	lb.Write([]byte("Testing with pattern 0xaa: 1.50% done, 0:01 elapsed. (0/0/0 errors)\b\b\b\b2.50% done, 0:02 elapsed. (1/0/0 errors)\b\b"))
	if st := job.snapshot(); st.Percent != 2.5 || st.ReadErrors != 1 {
		t.Fatalf("progress not parsed: %+v", st)
	}
}

func TestOpenFailureIsNotReportedHealthy(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho '{\"smartctl\":{\"exit_status\":2}}'\nexit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "smartctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	info, err := GetSmartInfo("/dev/sda")
	if info != nil || err == nil {
		t.Fatalf("got info=%+v err=%v", info, err)
	}
}
