package duomu

// The Responses API counts reasoning and visible text against the same
// output budget. Allow room for both before the structured summary ends.
const (
	kbResponsesSummaryMaxTokens    = 4096
	kbResponsesSinglePassMaxTokens = 6144
)

// OpenAI Responses requires every property of a strict schema to be required.
// Empty arrays represent absent evidence for projects, people and points.
const kbCompressSinglePassResponseFormat = `{
  "type": "json_schema",
  "name": "knowledge_base_summary_single_pass",
  "strict": true,
  "schema": {
    "type": "object",
    "additionalProperties": false,
    "required": ["summary", "one_line", "importance", "relevance", "tags", "projects", "people", "points"],
    "properties": {
      "summary": {"type": "string"},
      "one_line": {"type": "string"},
      "importance": {"type": "string", "enum": ["P0", "P1", "P2", "P3"]},
      "relevance": {"type": "integer", "minimum": 0, "maximum": 100},
      "tags": {"type": "array", "items": {"type": "string"}},
      "projects": {
        "type": "array",
        "items": {
          "type": "object",
          "additionalProperties": false,
          "required": ["name", "kind", "aliases", "update", "my_role"],
          "properties": {
            "name": {"type": "string"},
            "kind": {"type": "string", "enum": ["short", "long"]},
            "aliases": {"type": "array", "items": {"type": "string"}},
            "update": {"type": "string"},
            "my_role": {"type": "string"}
          }
        }
      },
      "people": {
        "type": "array",
        "description": "Only real humans (DM or group) with concrete owned deliverables, ongoing roles, or sustained collaboration; omit greetings, one-off feedback, or single schedule syncs.",
        "items": {
          "type": "object",
          "additionalProperties": false,
          "required": ["name", "note"],
          "properties": {
            "name": {"type": "string"},
            "note": {"type": "string", "description": "One sentence stating concrete ownership, ongoing role, or sustained collaboration."}
          }
        }
      },
      "points": {
        "type": "array",
        "maxItems": 8,
        "description": "Reusable knowledge points extracted directly from raw new messages; return [] when none. Bind plans/thresholds to exact product/version and distinguish confirmed facts from plans, hypotheses, proposals, relays, or pending rollouts.",
        "items": {
          "type": "object",
          "additionalProperties": false,
          "required": ["topic", "path", "kind", "text", "why", "when"],
          "properties": {
            "topic": {"type": "string", "maxLength": 60},
            "path": {"type": "array", "maxItems": 2, "items": {"type": "string", "maxLength": 60}},
            "kind": {"type": "string", "enum": ["concept", "decision", "practice", "pitfall", "fact", "question"]},
            "text": {"type": "string", "maxLength": 160, "description": "Self-contained fact, decision, threshold, owner, latest deadline, or pitfall bound to exact version/scope (target <=100 chars)."},
            "why": {"type": "string", "maxLength": 160, "description": "Optional rationale, root cause, or rejected old option (target <=80 chars)."},
            "when": {"type": "string", "description": "YYYY-MM-DD confirmation date or empty string."}
          }
        }
      }
    }
  }
}`

// Legacy compress format without inline points (used when legacy_extract is enabled).
const kbCompressResponseFormat = `{
  "type": "json_schema",
  "name": "knowledge_base_summary",
  "strict": true,
  "schema": {
    "type": "object",
    "additionalProperties": false,
    "required": ["summary", "one_line", "importance", "relevance", "tags", "projects", "people"],
    "properties": {
      "summary": {"type": "string"},
      "one_line": {"type": "string"},
      "importance": {"type": "string", "enum": ["P0", "P1", "P2", "P3"]},
      "relevance": {"type": "integer", "minimum": 0, "maximum": 100},
      "tags": {"type": "array", "items": {"type": "string"}},
      "projects": {
        "type": "array",
        "items": {
          "type": "object",
          "additionalProperties": false,
          "required": ["name", "kind", "aliases", "update", "my_role"],
          "properties": {
            "name": {"type": "string"},
            "kind": {"type": "string", "enum": ["short", "long"]},
            "aliases": {"type": "array", "items": {"type": "string"}},
            "update": {"type": "string"},
            "my_role": {"type": "string"}
          }
        }
      },
      "people": {
        "type": "array",
        "items": {
          "type": "object",
          "additionalProperties": false,
          "required": ["name", "note"],
          "properties": {
            "name": {"type": "string"},
            "note": {"type": "string"}
          }
        }
      }
    }
  }
}`
