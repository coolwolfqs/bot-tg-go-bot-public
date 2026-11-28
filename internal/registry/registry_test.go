package registry

import (
	"reflect"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"tg-go-bot/internal/whitelist"
)

func TestDispatchUsesExplicitStagesAndEventKinds(t *testing.T) {
	whitelist.ResetForTest()
	t.Cleanup(whitelist.ResetForTest)

	seen := make([]string, 0, 3)
	router := New()
	newHandler := func(name string, stage Stage, events []EventKind) *Handler {
		return &Handler{
			Name:       name,
			Stage:      stage,
			EventKinds: events,
			Match:      func(tgbotapi.Update) bool { return true },
			Handle: func(_ *tgbotapi.BotAPI, _ tgbotapi.Update) bool {
				seen = append(seen, name)
				return false
			},
		}
	}

	// Register in the opposite order to prove that module load order does not
	// define the safety pipeline.
	router.Register(newHandler("content", StageContent, []EventKind{EventMessage}))
	router.Register(newHandler("callback", StageCallback, []EventKind{EventCallback}))
	router.Register(newHandler("exemption", StageExemption, []EventKind{EventMessage}))

	router.Dispatch(nil, tgbotapi.Update{Message: &tgbotapi.Message{Text: "hello"}})
	if want := []string{"exemption", "content"}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("message stage/event order=%v want=%v", seen, want)
	}

	seen = nil
	router.Dispatch(nil, tgbotapi.Update{CallbackQuery: &tgbotapi.CallbackQuery{ID: "callback"}})
	if want := []string{"callback"}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("callback dispatch=%v want=%v", seen, want)
	}
}

func TestRegisterMigratesLegacyPriorityToStage(t *testing.T) {
	router := New()
	h := &Handler{
		Name:     "legacy-command",
		Priority: 2,
		Match:    func(tgbotapi.Update) bool { return true },
		Handle:   func(*tgbotapi.BotAPI, tgbotapi.Update) bool { return false },
	}
	router.Register(h)
	if h.Stage != StageCommand {
		t.Fatalf("legacy priority stage=%q want=%q", h.Stage, StageCommand)
	}
}
