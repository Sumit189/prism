package main

import (
	"reflect"
	"strings"
	"testing"
)

const seedSample = `## service billing
repo: acme/billing
serves: POST /v1/charges, POST /v1/refunds
summary: Payments service behind BILLING_URL; stores saved cards.

## sink logger.*
kind: log
destination: stdout -> CloudWatch -> Datadog

## data_class SENSITIVE.payment
fields: saved_cards, payment*, Payment.card

## sanitizer UtilService.getFormatString
covers: log; types: string
note: Objects pass through unredacted.

## allow SENSITIVE.payment -> internal_api env:BILLING_URL
reason: our billing service, same trust boundary.

## note architecture
api is the monolith; billing and the push service are separate.
`

func TestParseSeed(t *testing.T) {
	facts := parseSeed(seedSample, "acme/api")
	by := map[string]Fact{}
	for _, f := range facts {
		by[f.Kind+" "+f.Name] = f
		if f.Status != "confirmed" || f.Source != "seed" {
			t.Errorf("%s: status %s source %s", f.Name, f.Status, f.Source)
		}
	}
	if f := by["sanitizer UtilService.getFormatString"]; f.Attrs["covers"] != "log" || f.Attrs["types"] != "string" || f.Attrs["note"] != "" && f.Attrs["note"] != "Objects pass through unredacted." {
		t.Errorf("sanitizer attrs = %v", f.Attrs)
	}
	if f := by["data_class saved_cards"]; f.Object != "SENSITIVE.payment" {
		t.Errorf("fields did not expand: %+v", f)
	}
	if _, ok := by["data_class payment*"]; !ok {
		t.Error("glob field missing")
	}
	if f := by["route POST /v1/charges"]; f.Object != "billing" {
		t.Errorf("serves did not expand: %+v", f)
	}
	if f := by["allow SENSITIVE.payment"]; f.Attrs["sink_kind"] != "internal_api" || f.Object != "env:BILLING_URL" || f.Attrs["reason"] == "" {
		t.Errorf("allow = %+v", f)
	}
	if f := by["note architecture"]; !strings.Contains(f.Attrs["note"], "monolith") {
		t.Errorf("note = %+v", f)
	}
	cat := parseSeed(seedSample, "")
	if labelFor("paymentMethod", cat, true) != "SENSITIVE.payment" || labelFor("card", cat, true) != "SENSITIVE.payment" || labelFor("userId", cat, true) != "" {
		t.Error("labelFor with seed globs")
	}
}

func TestClassifySegments(t *testing.T) {
	for in, want := range map[string]string{
		"cardNumber": "SENSITIVE", "ssn": "SENSITIVE", "dob": "SENSITIVE", "passportNo": "SENSITIVE", "iban": "SENSITIVE",
		"email": "PII", "phoneNumber": "PII", "name": "PII", "nickname": "PII", "billingAddress": "PII",
		"chatText": "", "message": "", "moodScore": "", "riskLevel": "", "onboarding": "", // generic words are not sensitive on their own
		"queueName": "", "fileName": "", "messageCount": "", "cardCount": "", "cardType": "", "textLength": "", "contentType": "", "context": "", "pretext": "",
		"apiKey": "SECRET", "authToken": "SECRET", "password": "SECRET",
		"userId": "ID", "_id": "ID",
	} {
		if got := classify(in); got != want {
			t.Errorf("classify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoLeadForErrorMessageOrQueueName(t *testing.T) {
	files := parseDiff(`diff --git a/a.js b/a.js
--- a/a.js
+++ b/a.js
@@ -1,1 +1,3 @@
 function f(err, queueName) {
+  sails.log.error(err.message);
+  sails.log.info(queueName);
`)
	if leads := taintLeads(files, t.TempDir(), nil, 8); len(leads) != 0 {
		t.Errorf("noise leads: %+v", leads)
	}
}

// A sensitive model field flows into a function whose error path logs the payload.
func TestLeadsModelFieldToErrorLog(t *testing.T) {
	tree, mb := fixtureRepo(t, map[string]string{
		"api/models/Order.js": "module.exports = {\n  attributes: {\n    user: { model: 'user' },\n    notes: { type: 'json' },\n    cardNumber: { type: 'string' },\n    queueName: { type: 'string' },\n  },\n};\n",
		"api/services/BillingClient.js": `exports.handleRequest = function (opts, cb) {
  request.post({ url: process.env.billing_host + opts.endpoint, json: opts.body }, function (err, res, body) {
    if (err || res.statusCode !== 200) {
      logger.error('Billing call failed ' + JSON.stringify(body));
      return cb(err || body);
    }
    cb(null, body);
  });
};
`,
		"api/services/UtilService.js": "exports.redactText = function (s) { return '***'; };\n",
	}, map[string]string{
		"api/services/CheckoutService.js": `exports.saveOrderNotes = function (user, order, cb) {
  const order_notes = order.notes;
  BillingClient.handleRequest({ endpoint: '/v1/notes', body: { order_notes: order_notes } }, cb);
};
`,
	})
	cat := buildCatalog(tree, "origin/main", mb, "o/r")
	kinds := map[string]bool{}
	for _, f := range cat {
		kinds[f.Kind+" "+f.Name+" "+f.Object] = true
	}
	if !kinds["data_class notes SENSITIVE"] || !kinds["data_class cardNumber SENSITIVE"] || !kinds["sanitizer redactText "] || kinds["data_class queueName PII"] {
		t.Fatalf("catalog = %v", kinds)
	}
	diff, _ := git(tree, "diff", mb, "HEAD")
	leads := taintLeads(parseDiff(diff), tree, cat, 8)
	if len(leads) == 0 {
		t.Fatal("no leads")
	}
	top := leads[0]
	if top.Family != "confidentiality" || top.Label != "SENSITIVE" || top.SinkKind != "log" || top.Sink.Path != "api/services/BillingClient.js" || top.Sink.Line != 4 || top.Score < 3 || len(top.Via) != 1 {
		t.Errorf("top lead = %+v", top)
	}
	if !strings.Contains(renderLeads(leads, 3, 3), "BillingClient.js:4") {
		t.Error("rendered leads")
	}
	if p, _, _ := choosePreset("", parseDiff(diff), leads, nil); p.Name != "standard" {
		t.Error("a SENSITIVE->log lead must force standard")
	}
}

// Client input into LLM memory is an integrity lead, and a confidentiality allow must not hide it.
func TestIntegrityLeadNotSuppressedByAllow(t *testing.T) {
	files := parseDiff(`diff --git a/api/controllers/U.js b/api/controllers/U.js
--- a/api/controllers/U.js
+++ b/api/controllers/U.js
@@ -1,1 +1,4 @@
 exports.editMemory = function (req, res) {
+  const card = req.body.options[0].cardNumber;
+  AssistantService.updatePromptMemory({ fact: card });
+  logger.info(card);
`)
	cat := parseSeed("## allow SENSITIVE -> llm_prompt\nreason: our own model gateway\n", "")
	leads := taintLeads(files, t.TempDir(), cat, 8)
	var integ, confLLM, confLog bool
	for _, l := range leads {
		integ = integ || (l.Family == "integrity" && l.SinkKind == "llm_prompt" && l.Score >= 3)
		confLLM = confLLM || (l.Family == "confidentiality" && l.SinkKind == "llm_prompt")
		confLog = confLog || (l.Family == "confidentiality" && l.SinkKind == "log")
	}
	if !integ || confLLM || !confLog {
		t.Errorf("integrity=%v confidentiality-llm=%v (allowed, want false) confidentiality-log=%v: %+v", integ, confLLM, confLog, leads)
	}
}

func TestCheckFlow(t *testing.T) {
	src := map[string][]string{
		"a.js": {"function f(req) {", "  const t = req.body.text;", "  helper(t);", "}"},
		"b.js": {"function helper(x) {", "", "  sails.log.error(x);", "}"},
	}
	read := func(p string) []string { return src[p] }
	changedA2 := func(p string, n int) bool { return p == "a.js" && n == 2 }
	none := func(string, int) bool { return false }
	flow := func() *Flow {
		return &Flow{Family: "confidentiality",
			Source: FlowStep{Label: "SENSITIVE.payment", Path: "a.js", Line: 2, Code: "const t = req.body.text;"},
			Hops:   []FlowStep{{Path: "a.js", Line: 3, Code: "helper(t);"}},
			Sink:   FlowStep{Kind: "log", Path: "b.js", Line: 1, Code: "sails.log.error(x);"}} // off by 2: re-anchored
	}
	f := flow()
	if c := checkFlow(read, f, changedA2, nil); c.Failures != 0 || !c.Changed || f.Sink.Line != 3 {
		t.Errorf("exact/re-anchor: %+v sink line %d", c, f.Sink.Line)
	}
	f = flow()
	f.Source.Code, f.Hops[0].Code = "nope", "also nope"
	if c := checkFlow(read, f, changedA2, nil); c.Failures != 2 {
		t.Errorf("two failures: %+v", c)
	}
	if c := checkFlow(read, flow(), none, nil); c.Changed {
		t.Error("no changed step must be pre-existing")
	}
	allow := parseSeed("## allow SENSITIVE.payment -> log\nreason: scrubbed by the log pipeline\n", "")
	if c := checkFlow(read, flow(), changedA2, allow); !strings.Contains(c.Allowed, "scrubbed") {
		t.Errorf("allow: %+v", c)
	}
	f = flow()
	f.Hops[0].Repo = "o/other"
	if c := checkFlow(read, f, changedA2, nil); c.Failures != 0 || len(c.Notes) != 1 {
		t.Errorf("cross-repo hop is unchecked, not failed: %+v", c)
	}
	f = flow()
	f.Sanitizers = []FlowSanitizer{{Name: "UtilService.getFormatString", Covers: "no", Why: "object"}}
	if c := checkFlow(read, f, changedA2, parseSeed(seedSample, "")); len(c.Notes) != 1 {
		t.Errorf("sanitizer coverage disagreement should be flagged: %+v", c)
	}
}

// Two changed sanitizers in one hunk tie on score and dedup key: the same one wins on every run, and a lead's
// Sanitizers are listed in the same (sorted) order, so the prompt text doesn't change between runs of one diff.
func TestTaintLeadsDeterministic(t *testing.T) {
	files := parseDiff(`diff --git a/lib/clean.js b/lib/clean.js
--- a/lib/clean.js
+++ b/lib/clean.js
@@ -1,2 +1,4 @@ function wrap(redactPhi, maskSecret) {
 const a = 1;
+  const z = 0;
+  const redacted = redactPhi(maskSecret(a));
 const b = 2;
`)
	cat := []Fact{{Kind: "sanitizer", Name: "redactPhi"}, {Kind: "sanitizer", Name: "maskSecret"}, {Kind: "sanitizer", Name: "maskSecret"}}
	first := taintLeads(files, t.TempDir(), cat, 8)
	var hdr, guard *Lead
	for i := range first {
		if first[i].Source.Code == "maskSecret" || first[i].Source.Code == "redactPhi" {
			hdr = &first[i]
		} else if first[i].Label == "sanitizer" {
			guard = &first[i]
		}
	}
	if hdr == nil || hdr.Source.Code != "maskSecret" || guard == nil || strings.Join(guard.Sanitizers, ",") != "maskSecret,redactPhi" {
		t.Fatalf("leads: %+v", first)
	}
	for range 30 {
		if again := taintLeads(files, t.TempDir(), cat, 8); !reflect.DeepEqual(again, first) {
			t.Fatalf("a second run differs:\n%+v\n%+v", first, again)
		}
	}
}
