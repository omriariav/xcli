package read

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/render"
	"github.com/spf13/cobra"
)

func newBalance(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "balance",
		Short: "The API account's credit balance in USD (getUsageCredits)",
		Long: `One call to getUsageCredits (GET /2/usage/credits): the spendable total,
the prepaid and free parts, and each unexpired free grant with its expiry.
The total is max(0, prepaid + free); prepaid can be negative when paid
usage has overdrawn it. Needs OAuth 2.0 or a bearer token.`,
		Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			payload, err := a.Call(c.Context(), "getUsageCredits", app.CallInput{})
			if err != nil {
				return err
			}
			data := render.Obj(payload, "data")
			if data == nil {
				return notFound("credit balance", payload)
			}
			return emit(a, payload, func() string { return balanceMarkdown(data) })
		},
	}
}

func balanceMarkdown(data map[string]any) string {
	total, prepaid, free := money(data["total_balance"]), money(data["prepaid_balance"]), money(data["free_balance"])
	var b strings.Builder
	fmt.Fprintf(&b, "**Balance:** %s (prepaid %s, free %s)\n", usd(total), usd(prepaid), usd(free))
	for _, g := range render.List(data, "free_grants") {
		m, ok := g.(map[string]any)
		if !ok {
			continue
		}
		exp := "no expiry"
		if s := render.Str(m, "expires_at"); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				exp = "expires " + t.UTC().Format("2006-01-02 15:04 UTC")
			} else {
				exp = "expires " + s
			}
		}
		fmt.Fprintf(&b, "- Free grant: %s, %s\n", usd(money(m["amount"])), exp)
	}
	if prepaid != nil && prepaid.Sign() < 0 {
		fmt.Fprintf(&b, "**Note:** the prepaid balance is negative (%s): paid usage has overdrawn it.\n", usd(prepaid))
	}
	if total != nil && total.Sign() == 0 {
		b.WriteString("**Note:** no spendable credit is left; calls that cost credits will fail until credit is added.\n")
	}
	return b.String()
}

// money reads a JSON number (json.Number from App.Call, or a float or
// string) exactly, as a decimal; nil when absent or not a number.
func money(v any) *big.Rat {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = x
	case float64:
		s = fmt.Sprintf("%v", x)
	default:
		return nil
	}
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return nil
	}
	return r
}

// usd formats an amount with two decimals: $7.17, -$1.50, "?" if unknown.
func usd(r *big.Rat) string {
	if r == nil {
		return "?"
	}
	if r.Sign() < 0 {
		return "-$" + new(big.Rat).Neg(r).FloatString(2)
	}
	return "$" + r.FloatString(2)
}
