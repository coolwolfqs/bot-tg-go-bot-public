package moderation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestContextualVoteDoesNotBecomeGlobalTextOrAccountRule(t *testing.T) {
	// A vote is intentionally not stored in the shared cache or learning event
	// stream; a later message must pass through the normal contextual assessment.
	text := "你好"
	clearVerdictCache()
	defer clearVerdictCache()
	if _, _, ok := verdictCacheInst.get(text); ok {
		t.Fatal("contextual vote text must not be a global cached verdict")
	}
	dir := t.TempDir()
	t.Setenv("LEARNING_EVENTS_PATH", filepath.Join(dir, "events.jsonl"))
	if _, err := os.Stat(learningEventsPath()); !os.IsNotExist(err) {
		t.Fatalf("no production vote path may create a context-free learning event file: err=%v", err)
	}
	oldPath := modelPathForTest
	modelPathForTest = filepath.Join(dir, "spam_model.json")
	defer func() { modelPathForTest = oldPath }()
	persistMu.Lock()
	runtimeSpam = nil
	persistDirty = false
	persistMu.Unlock()
	if err := os.WriteFile(modelPathForTest, []byte(`{"vote_spam_words":["你好"],"vote_normal_words":["你好"],"vote_spam_users":[789]}`), 0600); err != nil {
		t.Fatal(err)
	}
	loadPersistedModel()
	var got persistedModel
	raw, err := os.ReadFile(modelPathForTest)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.VoteSpamWords)+len(got.VoteNormalWords)+len(got.VoteSpamUsers) != 0 {
		t.Fatalf("legacy vote rules survived: %+v", got)
	}
}
