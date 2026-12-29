package server

import (
	"context"
	"strings"
	"testing"
)

func TestResearchPresetSystemPrompt(t *testing.T) {
	standard := researchPresetSystemPrompt("")
	for _, want := range []string{
		"DEEP RESEARCH PRESET",
		"ALWAYS presents its findings in a live workspace artifact",
		"call create_artifact",
		"Never finish with a chat-only answer",
		"Do NOT force a portal",
		"Cite sources inline",
		"EFFORT: Quick orientation",
		"fixed chapters",
	} {
		if !strings.Contains(standard, want) {
			t.Errorf("standard preset missing %q", want)
		}
	}
	if strings.Contains(standard, "without creating files") {
		t.Errorf("standard preset must not allow chat-only research answers")
	}
	deep := researchPresetSystemPrompt("deep")
	if !strings.Contains(deep, "EFFORT: Thorough coverage") {
		t.Errorf("deep preset missing deep effort text")
	}
	exhaustive := researchPresetSystemPrompt("exhaustive")
	if !strings.Contains(exhaustive, "EFFORT: Maximum rigor") {
		t.Errorf("exhaustive preset missing exhaustive effort text")
	}
}

func TestArtifactLoopAppliesDeepResearchPreset(t *testing.T) {
	fake := newFakeOllamaRAGAgent()
	defer fake.Close()
	srv := newTestServer(t, fake.srv.URL)
	t.Chdir(t.TempDir())
	fake.chatSteps = []ragAgentChatStep{{content: "done"}}

	yes := true
	body := webToolChatBody(&yes, "")
	body.DeepResearch = &yes
	body.DeepResearchDepth = "deep"
	srv.runArtifactAgentLoop(context.Background(), &recordSink{}, body)

	reqs := fake.chatRequests()
	if len(reqs) == 0 {
		t.Fatal("no chat requests captured")
	}
	sys := systemMessagesText(reqs[0])
	if !strings.Contains(sys, "DEEP RESEARCH PRESET") {
		t.Errorf("research preset not injected into system prompt")
	}
	if !strings.Contains(sys, "EFFORT: Thorough coverage") {
		t.Errorf("deep effort text missing from system prompt")
	}
	// Research mode must no longer use the rigid old prompt or block artifacts.
	if strings.Contains(sys, "Make sure you publish") {
		t.Errorf("unexpected legacy portal instruction in prompt")
	}
}
