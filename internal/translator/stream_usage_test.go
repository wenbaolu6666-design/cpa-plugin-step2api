package translator

import (
	"strings"
	"testing"

	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

func TestFinalEventEmitsUsage(t *testing.T) {
	tr := NewStreamTranslator("step-5-preview")
	chunks := tr.TranslateEvent(stepstudio.StudioEvent{
		Type: stepstudio.EventFinal,
		Data: []byte(`{"message_id":"m1","usage":{"tokens_in":"1431","tokens_out":"64","cached_tokens":"1024"}}`),
	})
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(chunks))
	}
	frame := string(chunks[0])
	for _, want := range []string{`"prompt_tokens":1431`, `"completion_tokens":64`, `"cached_tokens":1024`, `"finish_reason":"stop"`} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame missing %s: %s", want, frame)
		}
	}
}

func TestUsageAfterFinishReasonIsPublishedOnce(t *testing.T) {
	tr := NewStreamTranslator("step-5-preview")
	delta := stepstudio.StudioEvent{
		Type: stepstudio.EventMessageDelta, Data: []byte("{\"finish_reason\":\"FINISH_REASON_LENGTH\"}"),
	}
	if chunks := tr.TranslateEvent(delta); len(chunks) != 0 || tr.SentFinish {
		t.Fatalf("message_delta closed stream before final usage: %q", chunks)
	}
	tr.TranslateEvent(stepstudio.StudioEvent{Type: stepstudio.EventMessageStop})
	final := stepstudio.StudioEvent{
		Type: stepstudio.EventFinal, Data: []byte("{\"usage\":{\"tokens_in\":\"20\",\"tokens_out\":\"4\",\"cached_tokens\":\"7\"}}"),
	}
	got := tr.TranslateEvent(final)
	if len(got) != 1 || !tr.SentFinish {
		t.Fatalf("expected one terminal frame, got %q", got)
	}
	for _, key := range []string{"\"prompt_tokens\":20", "\"total_tokens\":24", "\"cached_tokens\":7", "\"finish_reason\":\"length\""} {
		if !strings.Contains(string(got[0]), key) {
			t.Errorf("terminal frame missing %s", key)
		}
	}
	if duplicate := tr.TranslateEvent(stepstudio.StudioEvent{Type: stepstudio.EventDone}); len(duplicate) != 0 {
		t.Fatalf("unexpected duplicate terminal frame: %q", duplicate)
	}
}

func TestUsageFromMessageDeltaSurvivesMissingFinalUsage(t *testing.T) {
	tr := NewStreamTranslator("step-5-preview")
	tr.TranslateEvent(stepstudio.StudioEvent{
		Type: stepstudio.EventMessageDelta,
		Data: []byte("{\"finish_reason\":\"stop\",\"usage\":{\"tokens_in\":9,\"tokens_out\":2}}"),
	})
	tr.TranslateEvent(stepstudio.StudioEvent{Type: stepstudio.EventFinal, Data: []byte("{}")})
	chunks := tr.TranslateEvent(stepstudio.StudioEvent{Type: stepstudio.EventDone})
	if len(chunks) != 1 || !strings.Contains(string(chunks[0]), "\"total_tokens\":11") {
		t.Fatalf("message_delta usage was discarded: %q", chunks)
	}
}
