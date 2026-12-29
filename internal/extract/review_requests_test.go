package extract

import "testing"

func TestReviewRequestIsDistinctFromAnInstruction(t *testing.T) {
	for _, text := range []string{
		"Use SAML instead of OIDC for login.",
		"Please use SAML rather than OIDC for login.",
		"Switch from OIDC to SAML for login.",
		"Please migrate from OIDC to SAML for login.",
	} {
		choice, prior := ReviewChoice(text, false)
		if choice.Subject != "login" || choice.Object != "saml" || choice.Quote != text || prior != "oidc" {
			t.Errorf("unexpected review for %q: %+v %q", text, choice, prior)
		}
		if facts := Rules(Input{Text: text}); len(facts) != 0 {
			t.Errorf("persisted request %q: %+v", text, facts)
		}
	}
	if got := Rules(Input{Text: "Use SAML for login."}); len(got) != 1 || got[0].Subject != "login" || got[0].Object != "saml" {
		t.Fatalf("plain instruction changed %+v", got)
	}
	for _, text := range []string{
		"Should we move from OIDC to SAML for login?", "Please switch from OIDC to SAML for login?", "Switch from OIDC to SAML or LDAP for login.",
		"Please migrate from OIDC to OIDC for login.", "Switch from OIDC to auth/login.js for login.",
		"Do not use SAML instead of OIDC for login.", "Use SAML instead of OIDC for login. This is a hypothetical example.",
		"Use SAML instead of OIDC for login. This is only a proposal.", "Use SAML instead of OIDC for login. This is not approved.",
	} {
		if got, from := ReviewChoice(text, true); got != (Claim{}) || from != "" {
			t.Errorf("unsafe request %q: %+v %s", text, got, from)
		}
	}
}

func TestRoleChoiceRejectsUncertainStatements(t *testing.T) {
	for _, text := range []string{"We switched from A to B.", "They migrated from MySQL to PostgreSQL.", "For storage, we may use MySQL.",
		"CI might move from Jenkins to CircleCI.", "CI has moved from Monday to Tuesday.", "Hosting now uses tbd.",
		"Routing now uses docs/example.js.", "For tests, we now use Jest or Vitest.", "Builds now use Make.",
		"CI now uses a different engine.", "CI switched from Jenkins to Jenkins.", "CI switched from Jenkins to Travis?", "CI now uses Travis. We might reconsider."} {
		if choice, from, _ := RoleChoice(text, false); choice != (Claim{}) || from != "" {
			t.Errorf("unexpected choice for %q: %+v %s", text, choice, from)
		}
	}
}
