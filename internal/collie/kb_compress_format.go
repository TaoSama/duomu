package collie

// The Responses API counts reasoning and visible text against the same
// output budget. Allow room for both before the structured summary ends.
const kbResponsesSummaryMaxTokens = 4096

// OpenAI Responses requires every property of a strict schema to be required.
// Empty arrays represent absent evidence for projects and people.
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
