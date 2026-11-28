package moderation

import "testing"

func TestAINormalWarningNeedsCorroboration(t *testing.T) {
	tests := []struct {
		name string
		task aiTask
		want bool
	}{
		{"ordinary greeting with weak account context", aiTask{text: "刚进群先给各位大佬递杯奶茶", uScore: 45, persona: true}, false},
		{"plain hello during rotation", aiTask{text: "hello", rotationActive: true}, false},
		{"content evidence", aiTask{cScore: 40}, true},
		{"campaign evidence", aiTask{campaignRisk: true}, true},
		{"forwarded photo", aiTask{isForward: true, hasPhoto: true}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := warnAfterAINormal(&test.task); got != test.want {
				t.Fatalf("warnAfterAINormal = %t, want %t", got, test.want)
			}
		})
	}
}
