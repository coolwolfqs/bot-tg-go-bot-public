package moderation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPersistedModelDropsContextlessVoteLabels(t *testing.T) {
	dir := t.TempDir()
	oldPath := modelPathForTest
	modelPathForTest = filepath.Join(dir, "spam_model.json")
	defer func() { modelPathForTest = oldPath; ResetAdJudgedForTest() }()
	source := persistedModel{
		SpamTexts:      []string{"automatic detector sample"},
		RecentSamples:  []string{"contextual hello"},
		AdminSpamTexts: []string{"contextual spam"}, AdminNormalTexts: []string{"contextual normal"},
		VoteSpamWords: []string{"hello"}, VoteNormalWords: []string{"suspicious probe"}, VoteSpamUsers: []int64{456},
		AdJudgedUsers: []int64{123},
	}
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelPathForTest, raw, 0600); err != nil {
		t.Fatal(err)
	}
	persistMu.Lock()
	runtimeSpam = nil
	persistDirty = false
	persistMu.Unlock()
	ResetAdJudgedForTest()
	loadPersistedModel()
	if len(runtimeSpam) != 1 || runtimeSpam[0] != "automatic detector sample" {
		t.Fatalf("automatic samples must remain: %v", runtimeSpam)
	}
	if !wasAdJudged(123) {
		t.Fatal("weak account history must remain available for deeper review")
	}
	if wasAdJudged(456) {
		t.Fatal("vote-derived account verdict must be discarded")
	}
	rewritten, err := os.ReadFile(modelPathForTest)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(rewritten, &keys); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"recent_samples", "admin_spam_texts", "admin_normal_texts", "vote_spam_words", "vote_normal_words", "vote_spam_users"} {
		if _, ok := keys[key]; ok {
			t.Errorf("legacy contextual field %q survived migration", key)
		}
	}
	if _, ok := keys["spam_texts"]; !ok {
		t.Fatal("automatic spam samples were lost")
	}
	if _, ok := keys["ad_judged_users"]; !ok {
		t.Fatal("weak account history was lost")
	}
}
