package main

// JSON schemas for Claude's structured answers (--json-schema): the review, the verifier's verdict, the explainer
// and the answer to a question. obj, object, array and enum keep them short to write.

type obj = map[string]any

var str = obj{"type": "string"}
var integer = obj{"type": "integer"}

func object(props obj, required ...string) obj {
	return obj{"type": "object", "properties": props, "required": required}
}
func array(items obj) obj  { return obj{"type": "array", "items": items} }
func enum(v ...string) obj { return obj{"enum": v} }

var status = enum("added", "removed", "modified", "unchanged")

var reviewSchema = object(obj{
	"summary":     str,
	"walkthrough": array(object(obj{"path": str, "change": str}, "path", "change")),
	"risk":        enum("low", "medium", "high"),
	"risk_reason": str,
	"findings": array(object(obj{
		"path": str, "line": integer, "start_line": integer,
		"severity": enum("high", "medium", "low"),
		"category": enum("bug", "security", "performance", "reliability", "data", "maintainability", "convention", "tests", "overengineering"),
		"title":    str, "body": str, "suggestion": str, "confidence": obj{"type": "number"},
		"evidence": array(object(obj{"path": str, "line": integer, "code": str}, "path", "line", "code")),
		"repos":    crossRepoSchema,
		"flow":     flowSchema,
	}, "path", "line", "severity", "category", "title", "body", "confidence", "evidence")),
	"checklist": array(object(obj{"item": str, "status": enum("pass", "fail", "na"), "finding": integer}, "item", "status")),
	"questions": array(str),
	"heads_ups": array(object(obj{"repo": str, "path": str, "line": integer, "code": str, "note": str, "from": str}, "repo", "path", "line", "code", "note")),
}, "summary", "walkthrough", "risk", "risk_reason", "findings")

// crossRepoSchema: the other repositories one finding reaches (xrepo.go). A finding the model wrote with the older
// single "repo" still loads (rawFinding.Repo).
var crossRepoSchema = array(object(obj{
	"repo": str, "kind": enum("breaks", "needs_change"), "change": str, "path": str, "line": integer, "code": str,
}, "repo", "kind", "change", "path", "line", "code"))

var flowStep = object(obj{"path": str, "line": integer, "code": str, "note": str, "repo": str}, "path", "line", "code")

// sinkKinds is the vocabulary allowReason and the catalog match exactly. It only constrains raw model output, so
// review.json stays compatible.
var sinkKinds = enum("log", "error_tracker", "analytics", "third_party", "llm_prompt", "internal_api", "queue", "cache",
	"nosql", "sql", "exec", "redirect", "html", "response", "other")

var flowSchema = object(obj{
	"family":     enum("confidentiality", "integrity"),
	"source":     object(obj{"label": str, "path": str, "line": integer, "code": str, "repo": str}, "label", "path", "line", "code"),
	"hops":       array(flowStep),
	"sink":       object(obj{"kind": sinkKinds, "path": str, "line": integer, "code": str, "repo": str}, "kind", "path", "line", "code"),
	"sanitizers": array(object(obj{"name": str, "path": str, "line": integer, "covers": enum("yes", "no", "partial"), "why": str}, "name", "covers", "why")),
	"unverified": array(str),
}, "family", "source", "sink")

var check = object(obj{"answer": enum("yes", "no"), "ref": str}, "answer", "ref")

// impactCheck: "unproven" is an impact that rests on something outside the repository, "no" is none. A verdict from
// before it, or a model that only says yes or no, still loads.
var impactCheck = object(obj{"answer": enum("yes", "no", "unproven"), "ref": str}, "answer", "ref")

// verdictSchema v2: Go decides the status from checks; `verdict` stays for compatibility and for replay.
var verdictSchema = object(obj{
	"reason":         str,
	"checks":         object(obj{"present": check, "introduced": check, "reachable": check, "impact": impactCheck}, "present", "introduced", "reachable", "impact"),
	"verdict":        enum("confirmed", "refuted", "uncertain"),
	"confidence":     obj{"type": "number"},
	"suggestion_ok":  obj{"type": "boolean"},
	"corrected_line": integer,
	"severity":       enum("high", "medium", "low"),
	"flow":           object(obj{"broken_at": integer, "wrong_end": enum("source", "sink", "sanitizer", "none"), "catalog_note": str}, "broken_at", "wrong_end", "catalog_note"),
}, "reason", "checks", "verdict", "confidence")

var explainSchema = object(obj{
	"story":    str,
	"sequence": str,
	"lenses": array(object(obj{
		"id": str, "title": str, "description": str,
		"nodes": array(object(obj{
			"id": str, "label": str, "kind": str, "status": status, "group": str, "detail": str, "verdict": str,
			"changes": array(object(obj{"field": str, "before": str, "after": str}, "field")),
			"refs":    array(object(obj{"path": str, "line": integer}, "path", "line")),
		}, "id", "label", "kind", "status", "detail")),
		"edges": array(object(obj{"from": str, "to": str, "label": str, "status": status}, "from", "to", "status")),
		"steps": array(object(obj{"caption": str, "nodes": array(str), "edges": array(str)}, "caption", "nodes", "edges")),
	}, "id", "title", "description", "nodes", "edges", "steps")),
}, "story", "sequence", "lenses")

// mentionSchema is prism's answer to a mention on GitHub (mention.go): an answer, or a request to change code with a
// short imperative summary of the change (empty for an answer).
var mentionSchema = object(obj{
	"intent":         enum("answer", "change"),
	"reply":          str,
	"change_request": str,
}, "intent", "reply", "change_request")

// changeSchema is the change run's report (change.go): whether it changed the files, what it changed (for the reply)
// or why it didn't. prism reads what changed from git, never from this.
var changeSchema = object(obj{
	"done":    obj{"type": "boolean"},
	"summary": str,
	"reason":  str,
}, "done", "summary", "reason")
