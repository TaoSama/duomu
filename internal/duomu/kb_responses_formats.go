package duomu

type kbResponsesOutput struct {
	schema    string
	maxTokens int
}

// Responses counts reasoning tokens against the same cap as visible output.
// Topic points and project candidates are bounded collections. Project
// rewrites also need room for a long Markdown summary.
var kbTopicResponsesOutput = kbResponsesOutput{
	maxTokens: 4096,
	schema: `{
  "type": "json_schema", "name": "knowledge_base_topic_points", "strict": true,
  "schema": {
    "type": "object", "additionalProperties": false, "required": ["points"],
    "properties": {
      "points": {
        "type": "array", "maxItems": 6,
        "items": {
          "type": "object", "additionalProperties": false,
          "required": ["topic", "path", "kind", "text", "why", "when"],
          "properties": {
            "topic": {"type": "string", "maxLength": 60},
            "path": {"type": "array", "maxItems": 2, "items": {"type": "string", "maxLength": 60}},
            "kind": {"type": "string", "enum": ["concept", "decision", "practice", "pitfall", "fact", "question"]},
            "text": {"type": "string", "maxLength": 60},
            "why": {"type": "string", "maxLength": 60},
            "when": {"type": "string"}
          }
        }
      }
    }
  }
}`,
}

var kbProjectDiscoveryResponsesOutput = kbResponsesOutput{
	maxTokens: 4096,
	schema: `{
  "type": "json_schema", "name": "knowledge_base_project_candidates", "strict": true,
  "schema": {
    "type": "object", "additionalProperties": false, "required": ["projects"],
    "properties": {
      "projects": {
        "type": "array", "maxItems": 3,
        "items": {
          "type": "object", "additionalProperties": false,
          "required": ["name", "kind", "evidence"],
          "properties": {
            "name": {"type": "string"},
            "kind": {"type": "string", "enum": ["short", "long"]},
            "evidence": {"type": "string"}
          }
        }
      }
    }
  }
}`,
}

var kbProjectRewriteResponsesOutput = kbResponsesOutput{
	maxTokens: 6144,
	schema: `{
  "type": "json_schema", "name": "knowledge_base_project_summary", "strict": true,
  "schema": {
    "type": "object", "additionalProperties": false,
    "required": ["summary", "one_line", "goal", "kind", "status", "importance", "relevance", "tags", "keywords"],
    "properties": {
      "summary": {"type": "string"},
      "one_line": {"type": "string"},
      "goal": {"type": "string"},
      "kind": {"type": "string", "enum": ["short", "long"]},
      "status": {"type": "string", "enum": ["active", "paused", "done"]},
      "importance": {"type": "string", "enum": ["P0", "P1", "P2", "P3"]},
      "relevance": {"type": "integer", "minimum": 0, "maximum": 100},
      "tags": {"type": "array", "items": {"type": "string"}},
      "keywords": {"type": "array", "items": {"type": "string"}}
    }
  }
}`,
}

var kbTopicMergeResponsesOutput = kbResponsesOutput{
	maxTokens: 12000,
	schema: `{
  "type": "json_schema", "name": "knowledge_base_topic_merge", "strict": true,
  "schema": {
    "type": "object", "additionalProperties": false,
    "required": ["note", "ops"],
    "properties": {
      "note": {"type": "string"},
      "ops": {
        "type": "array",
        "items": {
          "type": "object", "additionalProperties": false,
          "required": ["op", "id", "from", "path", "kind", "text", "why"],
          "properties": {
            "op": {"type": "string", "enum": ["add", "update", "drop"]},
            "id": {"type": "string"},
            "from": {"type": "array", "items": {"type": "string"}},
            "path": {"type": ["array", "null"], "items": {"type": "string"}},
            "kind": {"type": "string"},
            "text": {"type": "string"},
            "why": {"type": "string"}
          }
        }
      }
    }
  }
}`,
}

var kbDedupeResponsesOutput = kbResponsesOutput{
	maxTokens: 1024,
	schema: `{
  "type": "json_schema", "name": "knowledge_base_project_dedupe", "strict": true,
  "schema": {
    "type": "object", "additionalProperties": false,
    "required": ["same", "sure", "keep", "reason"],
    "properties": {
      "same": {"type": "boolean"},
      "sure": {"type": "boolean"},
      "keep": {"type": "string", "enum": ["A", "B", ""]},
      "reason": {"type": "string"}
    }
  }
}`,
}

var kbItemsResponsesOutput = kbResponsesOutput{
	maxTokens: 6000,
	schema: `{
  "type": "json_schema", "name": "knowledge_base_item_tags", "strict": true,
  "schema": {
    "type": "object", "additionalProperties": false,
    "required": ["items"],
    "properties": {
      "items": {
        "type": "array",
        "items": {
          "type": "object", "additionalProperties": false,
          "required": ["id", "importance", "relevance", "tags", "project", "note"],
          "properties": {
            "id": {"type": "string"},
            "importance": {"type": "string", "enum": ["P0", "P1", "P2", "P3"]},
            "relevance": {"type": "integer", "minimum": 0, "maximum": 100},
            "tags": {"type": "array", "items": {"type": "string"}},
            "project": {"type": "string"},
            "note": {"type": "string"}
          }
        }
      }
    }
  }
}`,
}
