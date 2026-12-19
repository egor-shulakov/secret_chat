package main

import (
	"hash/fnv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// mockWordBanks provides deterministic, A-Z-starting words for MOCK_MODE.
// The output is a stub (not an LLM), but every response round-trips through the
// real normalize -> validate pipeline and matches the target letters 100%.
var mockWordBanks = map[rune][]string{
	'A': {"absolutely", "actually", "apparently", "anyway", "already", "almost", "always", "appreciate"},
	'B': {"basically", "better", "before", "both", "being", "bring", "between", "building"},
	'C': {"currently", "could", "clearly", "come", "checking", "calling", "considering", "craving"},
	'D': {"definitely", "doing", "down", "during", "decided", "dealing", "downloading", "doubling"},
	'E': {"everyone", "enjoys", "eats", "especially", "enough", "even", "easily", "expecting", "eventually"},
	'F': {"finally", "first", "for", "from", "finding", "feeling", "fixing", "fresh"},
	'G': {"generally", "getting", "going", "good", "gonna", "glad", "genuinely", "grabbing"},
	'H': {"honestly", "hopefully", "having", "here", "happy", "hardly", "holding", "heading"},
	'I': {"ideally", "it", "if", "in", "into", "imagining", "interested", "inviting"},
	'J': {"just", "joining", "joking", "juggling", "jumping", "judging", "jamming", "jotting"},
	'K': {"kindly", "keeping", "kinda", "knowing", "kicking", "keen", "key", "knocking"},
	'L': {"likely", "later", "let's", "looking", "loving", "leaving", "loading", "least"},
	'M': {"maybe", "mostly", "meanwhile", "many", "more", "moving", "making", "might"},
	'N': {"normally", "not", "never", "now", "next", "needing", "noticing", "nearly"},
	'O': {"obviously", "only", "or", "on", "once", "open", "ordering", "otherwise"},
	'P': {"probably", "please", "pretty", "people", "planning", "picking", "putting", "possibly"},
	'Q': {"quickly", "quite", "quietly", "questioning", "quenching", "queued", "quitting", "quoting"},
	'R': {"really", "right", "rather", "reading", "running", "ready", "reminding", "rebooting"},
	'S': {"seriously", "so", "still", "some", "sounds", "seeing", "sorting", "simply"},
	'T': {"totally", "tonight", "then", "there", "together", "trying", "tacos", "thinking"},
	'U': {"usually", "up", "under", "until", "using", "updating", "unlikely", "utterly"},
	'V': {"very", "vibing", "viewing", "visiting", "vaguely", "vividly", "voting", "verifying"},
	'W': {"well", "we", "with", "would", "waiting", "wondering", "working", "watching"},
	'X': {"xenial", "xenon", "xeroxed", "xylophones", "x-raying", "xeroxing", "xylophone", "xenobiology"},
	'Y': {"you", "your", "yeah", "yesterday", "yet", "yum", "yearning", "young"},
	'Z': {"zero", "zesty", "zooming", "zucchini", "zillions", "zipping", "zen", "zealous"},
}

// mockCuratedPhrases are hand-written, deterministic covers for common demo
// secrets. Each sentence's word initials spell the map key exactly. Other
// secrets fall back to the A-Z word banks above.
var mockCuratedPhrases = map[string][]string{
	"MEET": {
		"Maybe everyone eats tacos.",
		"Most engineers eventually test.",
		"Maybe everyone enjoys talking.",
	},
	"HELLO": {
		"Hey everyone, let's load Ollama.",
		"Honestly everyone loves lazy onboarding.",
	},
	"TEST": {
		"Totally everyone saw that.",
		"Tomorrow everything seems tricky.",
	},
	"PIZZA": {
		"Please invite Zoe, Zack, Alex.",
		"Please, I'm zealously zapping appetizers.",
	},
	"HI": {
		"Hello, indeed.",
		"Honestly, incredible.",
	},
	"OK": {
		"Okay, kudos.",
		"Obviously keen.",
	},
	"SECRET": {
		"Seriously everyone can read every text.",
		"Some engineers clearly really enjoy testing.",
	},
	"CODE": {
		"Could our deploy explode?",
		"Currently our docker executes.",
	},
	"YES": {
		"Yeah, everything's sorted.",
		"Your estimate stands.",
	},
	"NO": {
		"Not obviously.",
		"Never outstanding.",
	},
	"BYE": {
		"Better yet, enjoy.",
		"Bring your espresso.",
	},
	"LOVE": {
		"Let's order very expensive.",
		"Lately our vibe elevated.",
	},
}

func mockCuratedPhrase(secret, sender string, variation int) string {
	phrases := mockCuratedPhrases[secret]
	if len(phrases) == 0 {
		return ""
	}
	idx := variation
	if sender == "B" {
		idx++
	}
	idx %= len(phrases)
	if idx < 0 {
		idx += len(phrases)
	}
	return phrases[idx]
}

func mockSeed(scenario, sender string, history []HistoryMessage, targets []rune) uint64 {
	h := fnv.New64a()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	write(scenario)
	write(sender)
	write(string(targets))
	for _, msg := range history {
		write(msg.Sender)
		write(msg.Cover)
	}
	return h.Sum64()
}

// splitmix64 is a tiny stable mixer so mock selection stays deterministic
// across Go releases.
func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	z := x
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// mockFirstLetterWords picks one bank word per target letter. The variation
// offset rotates every pick, so regenerating always produces fresh wording.
func mockFirstLetterWords(targets []rune, seed uint64, variant int) []string {
	words := make([]string, len(targets))
	for i, target := range targets {
		bank := mockWordBanks[target]
		if len(bank) == 0 {
			continue
		}
		h := splitmix64(seed + uint64(i+1)*0x9e3779b97f4a7c15)
		idx := (int(h%uint64(len(bank))) + variant) % len(bank)
		if idx < 0 {
			idx += len(bank)
		}
		if i > 0 && bank[idx] == words[i-1] && len(bank) > 1 {
			idx = (idx + 1) % len(bank)
		}
		words[i] = bank[idx]
	}
	return words
}

// mockCoverText creates a deterministic cover for any A-Z secret. Common demo
// secrets use curated sentences; everything else uses the active formula's
// mock word builder with light punctuation and casing.
func mockCoverText(scenario, sender string, history []HistoryMessage, targets []rune, variation int, def formulaDef) string {
	if def.Info.ID == FormulaFirstLetter {
		if phrase := mockCuratedPhrase(string(targets), sender, variation); phrase != "" {
			return phrase
		}
	}

	seed := mockSeed(scenario, sender, history, targets)
	words := []string(nil)
	if def.MockWords != nil {
		words = def.MockWords(targets, seed, variation)
	}
	if len(words) == 0 {
		return ""
	}
	words = append([]string(nil), words...)
	for i := range words {
		words[i] = strings.TrimSpace(words[i])
	}
	words[0] = capitalizeFirst(words[0])
	if last := words[len(words)-1]; last != "" {
		r, _ := utf8.DecodeLastRuneInString(last)
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' || r == '"' {
			words[len(words)-1] = last + "."
		}
	}
	return strings.Join(words, " ")
}

func capitalizeFirst(word string) string {
	if word == "" {
		return word
	}
	r, size := utf8.DecodeRuneInString(word)
	return string(unicode.ToUpper(r)) + word[size:]
}
