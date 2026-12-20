package review

import (
	"context"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/documents"
	"web-crawler/internal/llm"
)

func TestIsInterstitialDetectsChallengesAndWalls(t *testing.T) {
	cases := []struct {
		name  string
		title string
		text  string
	}{
		{
			name:  "cloudflare just a moment title",
			title: "Just a moment...",
			text:  "example.com needs to review the security of your connection before proceeding.",
		},
		{
			name:  "cloudflare attention required",
			title: "Attention Required! | Cloudflare",
			text:  "Sorry, you have been blocked. You are unable to access example.org.",
		},
		{
			name:  "checking your browser",
			title: "Checking your browser before accessing example.com",
			text:  "This process is automatic. Your browser will redirect shortly.",
		},
		{
			name:  "enable javascript and cookies",
			title: "Security Check",
			text:  "Please enable JavaScript and cookies to continue loading this resource.",
		},
		{
			name:  "ray id with cloudflare challenge text",
			title: "Blocked",
			text:  "Your request was blocked by security rules. Cloudflare Ray ID: 8a1b2c3d4e5f6789.",
		},
		{
			name:  "ddos-guard",
			title: "DDoS-Guard",
			text:  "Checking your browser before accessing the requested site.",
		},
		{
			name:  "verifying you are human",
			title: "Verification",
			text:  "Verifying you are human. This may take a few seconds.",
		},
		{
			name:  "verify you are human",
			title: "Security",
			text:  "Please verify you are human by completing the action below.",
		},
		{
			name:  "short access denied",
			title: "Access Denied",
			text:  "You don't have permission to access this page on this server.",
		},
		{
			name:  "short 403 forbidden",
			title: "403 Forbidden",
			text:  "nginx/1.25.4",
		},
		{
			name:  "short are you a robot",
			title: "Verification Required",
			text:  "Are you a robot? Complete the challenge below to proceed.",
		},
		{
			name:  "short captcha wall",
			title: "Human Check",
			text:  "Please solve the CAPTCHA to prove you are not an automated crawler.",
		},
		{
			name:  "short please enable cookies",
			title: "Cookies Required",
			text:  "Please enable cookies in your browser settings to view this site.",
		},
		{
			name:  "very short paywall stub",
			title: "Exclusive Analysis",
			text:  "This report covers recent semiconductor trends. Subscribe to continue reading.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocked, reason := IsInterstitial(tc.title, tc.text)
			if !blocked || reason == "" {
				t.Errorf("IsInterstitial(%q, ...) = (%v, %q), want (true, non-empty reason)", tc.title, blocked, reason)
			}
		})
	}
}

func TestIsInterstitialAllowsSubstantiveArticles(t *testing.T) {
	longCloudflareArticle := strings.Repeat(
		"Modern web application firewalls use JavaScript challenges, TLS fingerprinting, and behavioral telemetry "+
			"to separate automated scrapers from interactive browsers. When a visitor encounters a 'Just a moment...' "+
			"interstitial or a 'Checking your browser' screen with a 'Verify you are human' prompt and a 'Ray ID:' "+
			"diagnostic token, the edge proxy is evaluating proof-of-work and browser integrity signals. "+
			"Similarly, DDoS-Guard and Cloudflare Attention Required pages return HTTP 403 Forbidden or Access Denied "+
			"responses alongside a CAPTCHA challenge when heuristics flag anomalous traffic. ",
		10,
	)

	longCaptchaArticle := strings.Repeat(
		"Completely Automated Public Turing tests to tell Computers and Humans Apart (CAPTCHA) have evolved "+
			"from distorted text puzzles to invisible risk scoring. Researchers studying accessibility found that "+
			"'Are you a robot' prompts, 'Access Denied' walls, '403 Forbidden' errors, and 'Please enable cookies' "+
			"notices disproportionately block assistive technologies. ",
		10,
	)

	mediumArticleWithNewsletterCTA := strings.Repeat(
		"Distributed consensus protocols rely on quorum intersection to guarantee safety across asynchronous networks. "+
			"In Raft and Paxos variants, leader leases can reduce read latency when clock drift stays bounded. ",
		5,
	) + " Enjoyed this deep dive? Subscribe to continue reading our weekly systems engineering digest."

	cases := []struct {
		name  string
		title string
		text  string
	}{
		{
			name:  "long technical article about cloudflare challenges",
			title: "How Cloudflare's Just a Moment and Turnstile Challenges Work",
			text:  longCloudflareArticle,
		},
		{
			name:  "long technical article about captchas and 403 walls",
			title: "A History of CAPTCHA and Bot Mitigation Systems",
			text:  longCaptchaArticle,
		},
		{
			name:  "substantive article over 600 chars with subscribe cta",
			title: "Leader Leases in Distributed Consensus",
			text:  mediumArticleWithNewsletterCTA,
		},
		{
			name:  "normal research paper abstract",
			title: "Memory-Safe Systems Programming in Rust",
			text:  "Ownership and borrowing enable deterministic memory management without a tracing garbage collector.",
		},
		{
			name:  "benign ray id without challenge terms",
			title: "Telemetry Format Specification",
			text:  "Each log entry includes a trace identifier such as Ray ID: 42ab99 for correlating distributed spans.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocked, reason := IsInterstitial(tc.title, tc.text)
			if blocked {
				t.Errorf("IsInterstitial(%q, len=%d) = (true, %q), want (false, \"\")", tc.title, len(tc.text), reason)
			}
		})
	}
}

func TestReviewerRejectsInterstitialBeforeCallingLLM(t *testing.T) {
	chat := &scriptedChat{replies: []llm.Response{
		calls("verdict", `{"decision": "index", "summary": "Should never be called."}`),
	}}
	r, store := newReviewer(chat, nil)
	// A slow turn verifies the deterministic guard returns before waiting on LLM turn slots.
	r.Waits(slowTurn{wait: time.Hour})

	interstitialDoc := &documents.Document{
		URL:     "https://protected.example.com/paper",
		Title:   "Just a moment...",
		Content: "Verifying you are human. Enable JavaScript and cookies to continue. Ray ID: 9012abcd.",
	}

	keep, err := r.Admit(context.Background(), interstitialDoc)
	if err != nil {
		t.Fatalf("Admit error: %v", err)
	}
	if keep {
		t.Fatalf("Admit = true, want false for Cloudflare interstitial")
	}
	if len(chat.requests) != 0 {
		t.Fatalf("LLM received %d requests, want 0", len(chat.requests))
	}

	v, ok := store.saved[interstitialDoc.URL]
	if !ok {
		t.Fatalf("expected skip verdict to be persisted")
	}
	if v.Decision != DecisionSkip || len(v.Reasons) != 1 || v.Reasons[0] != "error_page" || v.ToolCalls != 0 {
		t.Errorf("unexpected saved verdict: %+v", v)
	}
	if v.Model != "interstitial_guard" {
		t.Errorf("Model = %q, want interstitial_guard", v.Model)
	}
}
