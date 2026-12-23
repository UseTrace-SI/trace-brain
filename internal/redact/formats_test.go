package redact

import (
	"strings"
	"testing"
)

func TestTextMasksFurtherCredentialFormats(t *testing.T) {
	const long = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOP"
	for text, secret := range map[string]string{
		"DB_PASS=hunter2secretX":                               "hunter2secretX",
		"SMTP_PASS: hunter2":                                   "hunter2",
		"MYSQL_PWD=hunter2":                                    "hunter2",
		"CLIENT_CREDENTIAL=abcdefgh":                           "abcdefgh",
		`db_pass = "correct horse"`:                            "correct horse",
		`{"smtp_pwd": "hunter"}`:                               "hunter",
		"Server=h;Uid=u;Pwd=trombone;":                         "trombone",
		"passphrase: correct horse battery":                    "horse battery",
		"SSH_PASSPHRASE=Tr0ub4dor":                             "Tr0ub4dor",
		"curl -s -u admin:trombone https://x":                  "trombone",
		"curl --user 'admin:trombone' https://x":               "trombone",
		"mysql -h db -ptrombone shop":                          "trombone",
		"curl -u a:trom1 -u b:trom2 -u c:trombone https://x":   "trom",
		"mysql --password hunter2":                             "hunter2",
		`login --token "plainword"`:                            "plainword",
		"machine h login u password trombone":                  "trombone",
		"<password>trombone</password>":                        "trombone",
		"postgres://u:hun@ter2trombone@h/db":                   "ter2trombone",
		"postgres://u:pa/ss@host/db":                           "pa/ss",
		"Cookie: session=abcdef0123456789abcdef; theme=x":      "abcdef0123456789",
		"-H 'Authorization: ApiKey abc123abc123abc'":           "abc123abc123abc",
		"https://a.blob/x?sv=1&sig=" + long + "%3D":            long,
		"GOCSPX-abcdefghijklmnopqrstuvwx1234":                  "abcdefghijkl",
		"ya29.a0AfH6SMB" + long:                                "a0AfH6SMB",
		"dckr_" + "pat_abcdefghijklmnopqrstuvwxyz0":            "abcdefghijkl",
		"xai-" + long:                                          long,
		"gsk_" + long:                                          long,
		"lin_api_" + long:                                      long,
		"hvs.CAESIJ" + long:                                    long,
		"AGE-SECRET-KEY-1" + strings.Repeat("Q", 58):           "QQQQ",
		"sbp_" + strings.Repeat("ab12", 10):                    "ab12ab12",
		"dapi" + strings.Repeat("ab12", 8):                     "ab12ab12",
		"bot 123456789:AA" + long[:33]:                         long[:33],
		"discord MTIzNDU2Nzg5MDEyMzQ1Njc4.GabcdE." + long[:38]: long[:38],
	} {
		once := Redactor{}.Text(text)
		if strings.Contains(once, secret) || !strings.Contains(once, "⟨redacted:") {
			t.Errorf("%q => %q", text, once)
		}
		if twice := (Redactor{}).Text(once); twice != once {
			t.Errorf("a second pass changed %q to %q", once, twice)
		}
	}
}

func TestTextKeepsWhatOnlyLooksLikeAPassword(t *testing.T) {
	for _, text := range []string{
		"PWD=/home/ann/src OLDPWD=/tmp", "--- PASS: TestRetry (0.01s)", "PASS: 12 FAIL: 0", "RENDER_PASS = 3", "first_pass = compute()",
		"compass: north", "DB_PASS=$SECRET_FROM_CI", `DB_PASS="${DB_PASS}"`, "DB_PASS=$(cat pass)", "pass --password VALUE to log in", "use --token to log in",
		"docker build --secret id=npm,src=.npmrc .", "--password-stdin < file", "curl -u $USER:$PASS https://x", "curl https://x -o a:b",
		"http://localhost:8080/path/user@example", "postgres://localhost:5432/db?u=a@b", "https://h:80/@scope/pkg", "mysql -p shop", "cookie: yes",
		"the passphrase is never stored", "a virtual machine login page", "BY_PWD=1", "task-force", "main_pass := newPass(1)",
	} {
		if got := (Redactor{}).Text(text); got != text {
			t.Errorf("%q => %q", text, got)
		}
	}
}
