package read

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/xerr"
)

func TestBalance(t *testing.T) {
	cases := []struct {
		name, payload, want string
	}{
		{"live shape", `{"data":{"free_balance":0.0,"free_grants":[],"prepaid_balance":7.17,"total_balance":7.17}}`,
			"**Balance:** $7.17 (prepaid $7.17, free $0.00)\n"},
		{"grants and overdrawn prepaid",
			`{"data":{"free_balance":12.5,"free_grants":[{"amount":10,"expires_at":"2027-01-31T23:59:59Z"},{"amount":2.5}],"prepaid_balance":-1.505,"total_balance":10.995}}`,
			"**Balance:** $11.00 (prepaid -$1.51, free $12.50)\n" +
				"- Free grant: $10.00, expires 2027-01-31 23:59 UTC\n" +
				"- Free grant: $2.50, no expiry\n" +
				"**Note:** the prepaid balance is negative (-$1.51): paid usage has overdrawn it.\n"},
		{"empty", `{"data":{"free_balance":0,"free_grants":[],"prepaid_balance":-0.3,"total_balance":0}}`,
			"**Balance:** $0.00 (prepaid -$0.30, free $0.00)\n" +
				"**Note:** the prepaid balance is negative (-$0.30): paid usage has overdrawn it.\n" +
				"**Note:** no spendable credit is left; calls that cost credits will fail until credit is added.\n"},
		{"float artefacts", `{"data":{"free_balance":0.1,"free_grants":[],"prepaid_balance":0.2,"total_balance":0.30000000000000004}}`,
			"**Balance:** $0.30 (prepaid $0.20, free $0.10)\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := apptest.NewApp(t)
			env.Fake.PushJSON(200, c.payload)
			if err := run(env, "balance"); err != nil {
				t.Fatal(err)
			}
			r := env.Fake.Last()
			if env.Fake.Calls() != 1 || r.Method != "GET" || r.Path != "/2/usage/credits" || r.Operation != "getUsageCredits" || len(r.Query) != 0 {
				t.Errorf("request %s %s op %q query %v", r.Method, r.Path, r.Operation, r.Query)
			}
			if got := env.Out.String(); got != c.want {
				t.Errorf("markdown:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

func TestBalanceJSONAndErrors(t *testing.T) {
	payload := `{"data":{"free_balance":0.0,"free_grants":[],"prepaid_balance":7.17,"total_balance":7.17}}`
	env := apptest.NewApp(t, apptest.WithOptions(app.Options{JSON: true}))
	env.Fake.PushJSON(200, payload)
	if err := run(env, "balance"); err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(env.Out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(payload), &want)
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Errorf("--json = %s, want %s", gb, wb)
	}

	env = apptest.NewApp(t, apptest.WithDryRun())
	if err := run(env, "balance"); !errors.Is(err, app.ErrDryRun) || env.Fake.Calls() != 0 {
		t.Errorf("dry run: %v, %d calls", err, env.Fake.Calls())
	}

	env = apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"errors":[{"title":"Forbidden","detail":"no billing account"}]}`)
	if err := run(env, "balance"); xerr.ExitCode(err) != 5 {
		t.Errorf("no data: %v", err)
	}

	if err := run(apptest.NewApp(t), "balance", "extra"); xerr.ExitCode(err) != 2 {
		t.Errorf("extra argument: %v", err)
	}
}
