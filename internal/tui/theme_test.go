package tui

import "testing"

func TestThemeTokensAreDistinctAndSemantic(t *testing.T) {
	theme := DefaultTheme()
	tokens := []Token{
		TokenText, TokenMuted, TokenAccent, TokenSelected,
		TokenWarning, TokenDanger, TokenLabel, TokenRule,
	}
	seen := make(map[Style]Token)
	for _, tok := range tokens {
		st := theme.Style(tok)
		if prev, ok := seen[st]; ok && prev != tok {
			t.Errorf("tokens %v and %v share identical style %#v", prev, tok, st)
		}
		seen[st] = tok
	}
	if got := theme.Style(TokenAccent); !got.Bold {
		t.Errorf("Accent should be bold in default theme")
	}
	if got := theme.Style(TokenDanger); got.Fg == ColorDefault {
		t.Errorf("Danger should have a color in default theme")
	}
	if got := theme.Style(TokenSelected); !got.Reverse && got.Bg == ColorDefault {
		t.Errorf("Selected should be visibly distinguished")
	}
	if theme.IsNoColor() {
		t.Errorf("DefaultTheme should not be no-color")
	}
}

func TestNoColorThemeHasNoColors(t *testing.T) {
	theme := NoColorTheme()
	if !theme.IsNoColor() {
		t.Fatalf("NoColorTheme().IsNoColor() = false")
	}
	for _, tok := range []Token{
		TokenText, TokenMuted, TokenAccent, TokenSelected,
		TokenWarning, TokenDanger, TokenLabel, TokenRule,
	} {
		st := theme.Style(tok)
		if st.Fg != ColorDefault || st.Bg != ColorDefault {
			t.Errorf("token %v has color in no-color theme: %#v", tok, st)
		}
	}
	if !theme.Style(TokenSelected).Reverse {
		t.Errorf("Selected should use reverse video in no-color theme")
	}
	if !theme.Style(TokenMuted).Dim {
		t.Errorf("Muted should use dim in no-color theme")
	}
}

func TestThemeForEnvRespectsNoColor(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	if got := ThemeForEnv(env(map[string]string{})); got.IsNoColor() {
		t.Fatalf("plain environment selected no-color theme")
	}
	if got := ThemeForEnv(env(map[string]string{"NO_COLOR": "1"})); !got.IsNoColor() {
		t.Fatalf("NO_COLOR=1 did not select no-color theme")
	}
	if got := ThemeForEnv(env(map[string]string{"NO_COLOR": ""})); got.IsNoColor() {
		t.Fatalf("empty NO_COLOR must not disable color")
	}
	if got := ThemeForEnv(env(map[string]string{"TERM": "dumb"})); !got.IsNoColor() {
		t.Fatalf("TERM=dumb should select no-color theme")
	}
}

func TestStyleStringIsStable(t *testing.T) {
	st := Style{Fg: ColorCyan, Bg: ColorDefault, Bold: true}
	if got := st.String(); got != "fg=cyan bg=default bold" {
		t.Fatalf("Style.String() = %q", got)
	}
	if got := (Style{}).String(); got != "fg=default bg=default" {
		t.Fatalf("zero Style.String() = %q", got)
	}
}
