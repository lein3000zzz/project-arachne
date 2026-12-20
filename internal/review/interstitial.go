package review

import (
	"strings"
	"unicode/utf8"
)

const (
	// Challenge pages are compact; real articles that merely discuss Cloudflare
	// or CAPTCHAs carry longer substantive prose.
	maxChallengeRunes = 3500
	maxBotWallRunes   = 2500
	maxPaywallRunes   = 600
)

var challengeTitlePrefixes = []string{
	"just a moment",
	"attention required",
	"checking your browser",
	"ddos-guard",
	"verifying you are human",
	"verify you are human",
	"enable javascript and cookies to continue",
}

var challengePhrases = []string{
	"just a moment",
	"attention required",
	"checking your browser",
	"enable javascript and cookies to continue",
	"ddos-guard",
	"verifying you are human",
	"verify you are human",
}

var rayIDContextTerms = []string{
	"cloudflare",
	"checking",
	"security",
	"blocked",
	"challenge",
	"verify",
	"human",
	"browser",
	"access denied",
	"attention required",
	"just a moment",
	"performance & security",
	"unable to access",
}

var shortBotWallPhrases = []string{
	"access denied",
	"403 forbidden",
	"are you a robot",
	"captcha",
	"please enable cookies",
}

// IsInterstitial detects Cloudflare/DDoS challenges, bot walls, and stub access
// walls deterministically before invoking an LLM reviewer.
func IsInterstitial(title, text string) (bool, string) {
	titleNorm := normalizeInterstitialText(title)
	textNorm := normalizeInterstitialText(text)
	textRunes := utf8.RuneCountInString(textNorm)

	// Exact or prefix challenge titles catch interstitials even when the page
	// includes verbose boilerplate, unless the body is clearly a long article.
	if titleNorm != "" && textRunes < maxChallengeRunes {
		for _, prefix := range challengeTitlePrefixes {
			if strings.HasPrefix(titleNorm, prefix) {
				return true, "cloudflare/ddos challenge page (" + prefix + ")"
			}
		}
	}

	if textRunes < maxChallengeRunes {
		combined := titleNorm + "\n" + textNorm
		for _, phrase := range challengePhrases {
			if strings.Contains(combined, phrase) {
				return true, "cloudflare/ddos challenge page (" + phrase + ")"
			}
		}

		if strings.Contains(combined, "ray id:") {
			for _, term := range rayIDContextTerms {
				if strings.Contains(combined, term) {
					return true, "cloudflare challenge page (ray id)"
				}
			}
		}
	}

	if textRunes < maxBotWallRunes {
		combined := titleNorm + "\n" + textNorm
		for _, phrase := range shortBotWallPhrases {
			if strings.Contains(combined, phrase) {
				return true, "bot or access wall (" + phrase + ")"
			}
		}
	}

	if textRunes < maxPaywallRunes {
		combined := titleNorm + "\n" + textNorm
		if strings.Contains(combined, "subscribe to continue reading") {
			return true, "paywall stub (subscribe to continue reading)"
		}
	}

	return false, ""
}

func normalizeInterstitialText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}
