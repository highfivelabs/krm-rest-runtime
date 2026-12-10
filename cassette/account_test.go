// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cassette

import (
	"strings"
	"testing"
)

// What names a vendor account inside a response is redacted with nothing
// named in live.yaml: the account's host and its label wherever else it
// appears, its names, the external ID and the IAM user made for it. The
// vendor's own hosts and documentation's sample account stay.
func TestAccountIdentifiersRedactedByDefault(t *testing.T) {
	const (
		locator  = "QX83514"
		org      = "PLMKOIJ"
		name     = "UHBYGV9"
		external = "QX83514_SFCRole=2_Zm9vYmFy+bm90cmVhbA="
		arn      = "arn:aws:iam::918273645546:user/abc1-s-v2st0001"
		sub      = "acme-trial-7731"
		orgID    = "7261530"
	)
	k := NewKnown()
	k.Identify(Identities{})
	c := (&Cassette{Interactions: []Interaction{
		{Method: "GET", Path: "/api/v2/integrations/x", Status: 200, Response: `{"url":"https://` + strings.ToLower(locator) + `.us-east-2.aws.snowflakecomputing.com/oauth","account_locator":"` + locator + `",` +
			`"organization_name":"` + org + `","accountName":"` + name + `","storage_aws_external_id":"` + external + `","api_aws_iam_user_arn":"` + arn + `"}`},
		// A query's result is positional: no field names the values.
		{Method: "POST", Path: "/api/v2/statements", Status: 200, Response: `{"data":[["STORAGE_AWS_EXTERNAL_ID","` + external + `"],["` + arn + `","` + locator + `","` + org + `"]]}`},
		{Method: "GET", Path: "/services/P1", Status: 200, Response: `{"html_url":"https://` + sub + `.pagerduty.com/services/P1","self":"https://api.pagerduty.com/services/P1","note":"` + sub + `","role":"arn:aws:iam::123456789012:user/sample"}`},
		// Placeholders and placeholder words are not an account's.
		{Method: "GET", Path: "/schedules/P2", Status: 200, Response: `{"a":"https://subdomain.pagerduty.com/p","b":"https://{{cred:subdomain}}.pagerduty.com/p"}`},
		{Method: "GET", Path: "/api/v2/monitor/1", Status: 200, Response: `{"org_id":` + orgID + `,"id":1,"nested":"{\"org_id\":` + orgID + `}"}`},
	}}).ScrubbedWith(NewScrubber(), nil, k)
	all := cassetteText(c)
	for _, v := range []string{locator, strings.ToLower(locator), org, name, external, "918273645546", sub, orgID} {
		if strings.Contains(all, v) {
			t.Errorf("%s is left:\n%s", v, all)
		}
	}
	for _, v := range []string{"https://api.pagerduty.com/services/P1", "arn:aws:iam::123456789012:user/sample", ".pagerduty.com/services/P1", `"org_id":0`, "https://subdomain.pagerduty.com/p", "https://{{cred:subdomain}}.pagerduty.com/p"} {
		if !strings.Contains(all, v) {
			t.Errorf("%s was redacted:\n%s", v, all)
		}
	}
}
