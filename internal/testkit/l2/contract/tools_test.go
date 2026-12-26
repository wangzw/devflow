package contract

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type objectExpect struct {
	Properties []string
	Required   []string
	Children   map[string]*objectExpect
}

var expectedToolSchemas = map[string]objectExpect{
	"session.register": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"directory", "name", "peers_address", "project", "takeover"}, Required: []string{"name"}},
		},
	},
	"session.rename": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"directory", "from", "peers_address", "project", "takeover", "to"}, Required: []string{"to"}},
		},
	},
	"session.handover": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"from", "to"}, Required: []string{"from", "to"}},
		},
	},
	"session.retire": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"name"}, Required: []string{"name"}},
		},
	},
	"ledger.create": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {
				Properties: []string{"causes", "items", "project", "reason"},
				Required:   []string{"items"},
				Children: map[string]*objectExpect{
					"causes": {Properties: []string{"id", "kind"}, Required: []string{"kind", "id"}},
					"items": {
						Properties: []string{"depends_on", "introduced_by", "issue", "kind", "parent", "title"},
						Required:   []string{"kind", "title"},
						Children: map[string]*objectExpect{
							"depends_on":    {Properties: []string{"blocks", "on", "reason", "until"}, Required: []string{"on", "until", "blocks", "reason"}},
							"introduced_by": {Properties: []string{"items", "unknown"}},
						},
					},
				},
			},
		},
	},
	"ledger.update": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {
				Properties: []string{"add_dependencies", "introduced_by", "issue", "item", "owner", "parent", "remove_dependencies", "title"},
				Required:   []string{"item"},
				Children: map[string]*objectExpect{
					"add_dependencies":    {Properties: []string{"blocks", "on", "reason", "until"}, Required: []string{"on", "until", "blocks", "reason"}},
					"introduced_by":       {Properties: []string{"items", "unknown"}},
					"remove_dependencies": {Properties: []string{"blocks", "on", "until"}, Required: []string{"on"}},
				},
			},
		},
	},
	"ledger.record": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {
				Properties: []string{"assignee", "base", "before", "branch", "causes", "commit", "event", "items", "metrics", "note", "occurred_at", "reason"},
				Required:   []string{"items", "event"},
				Children: map[string]*objectExpect{
					"causes":  {Properties: []string{"id", "kind"}, Required: []string{"kind", "id"}},
					"metrics": {Properties: []string{"name", "value"}, Required: []string{"name", "value"}},
				},
			},
		},
	},
	"ledger.delete": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"event", "reason"}, Required: []string{"event", "reason"}},
		},
	},
	"ledger.correct": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {
				Properties: []string{"base", "causes", "choice", "decision", "event", "metrics", "note", "occurred_at", "question", "reason", "why"},
				Required:   []string{"why"},
				Children: map[string]*objectExpect{
					"causes":  {Properties: []string{"id", "kind"}, Required: []string{"kind", "id"}},
					"metrics": {Properties: []string{"name", "value"}, Required: []string{"name", "value"}},
				},
			},
		},
	},
	"ledger.decide": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"choice", "item", "options", "project", "question", "reason", "source", "undo"}, Required: []string{"question", "choice"}},
		},
	},
	"ledger.raise": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"context", "item", "kind", "options", "project", "question", "recommendation"}, Required: []string{"kind", "question", "context"}},
		},
	},
	"ledger.resolve": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"pending", "resolution"}, Required: []string{"pending", "resolution"}},
		},
	},
	"ledger.start_wait": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {
				Properties: []string{"item", "kind", "occurred_at", "project", "reason", "waited_item", "waited_session"},
				Required:   []string{"kind", "reason"},
			},
		},
	},
	"ledger.end_wait": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"occurred_at", "wait"}, Required: []string{"wait"}},
		},
	},
	"ledger.link_agent": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"item", "kind", "ref"}, Required: []string{"item", "kind", "ref"}},
		},
	},
	"ledger.unlink_agent": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"link", "reason"}, Required: []string{"link", "reason"}},
		},
	},
	"ledger.show": {
		Properties: []string{"item", "project"},
	},
	"notify.events": {
		Properties: []string{"after", "woken", "pushed"},
	},
	"reconcile.list": {
		Properties: []string{"item", "project"},
	},
	"reconcile.dismiss": {
		Properties: []string{"body"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"ids", "reason"}, Required: []string{"ids", "reason"}},
		},
	},
	"train.accept": {
		Properties: []string{"body", "id", "project"},
		Required:   []string{"body", "id"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"reason", "requested_by"}, Required: []string{"reason", "requested_by"}},
		},
	},
	"train.cancel": {
		Properties: []string{"body", "id", "project"},
		Required:   []string{"body", "id"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"reason", "requested_by"}, Required: []string{"reason", "requested_by"}},
		},
	},
	"train.claim": {
		Properties: []string{"body", "project", "target"},
		Required:   []string{"body", "target"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"requested_by", "segments", "tag"}, Required: []string{"requested_by"}},
		},
	},
	"train.config": {
		Properties: []string{"project"},
	},
	"train.pause": {
		Properties: []string{"body", "project", "target"},
		Required:   []string{"body", "target"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"reason", "requested_by"}, Required: []string{"reason", "requested_by"}},
		},
	},
	"train.release": {
		Properties: []string{"project", "target"},
		Required:   []string{"target"},
	},
	"train.report": {
		Properties: []string{"limit", "project", "since", "target"},
		Required:   []string{"target"},
	},
	"train.segment": {
		Properties: []string{"id", "project"},
		Required:   []string{"id"},
	},
	"train.resume": {
		Properties: []string{"body", "project", "target"},
		Required:   []string{"body", "target"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"reason", "requested_by"}, Required: []string{"requested_by"}},
		},
	},
	"train.retry": {
		Properties: []string{"body", "id", "project"},
		Required:   []string{"body", "id"},
		Children: map[string]*objectExpect{
			"body": {Properties: []string{"requested_by"}, Required: []string{"requested_by"}},
		},
	},
	"train.status": {
		Properties: []string{"project", "target"},
		Required:   []string{"target"},
	},
	"train.submit": {
		Properties: []string{"body", "project"},
		Required:   []string{"body"},
		Children: map[string]*objectExpect{
			"body": {
				Properties: []string{"base", "branch", "head", "mode", "reason", "requested_by", "tag", "target"},
				Required:   []string{"base", "branch", "head", "requested_by", "target"},
			},
		},
	},
	"train.sync": {
		Properties: []string{"project", "target"},
		Required:   []string{"target"},
	},
}

type rawSchemaType string

func (t *rawSchemaType) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*t = rawSchemaType(single)
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*t = rawSchemaType(strings.Join(many, "|"))
	return nil
}

type rawInputSchema struct {
	Type                 rawSchemaType        `json:"type"`
	Properties           map[string]rawSchema `json:"properties"`
	Required             []string             `json:"required"`
	AdditionalProperties *bool                `json:"additionalProperties"`
	Defs                 map[string]rawSchema `json:"$defs"`
}

type rawSchema struct {
	Type                 rawSchemaType        `json:"type"`
	Properties           map[string]rawSchema `json:"properties"`
	Required             []string             `json:"required"`
	AdditionalProperties *bool                `json:"additionalProperties"`
	Items                *rawSchema           `json:"items"`
	Ref                  string               `json:"$ref"`
	Format               string               `json:"format"`
	Description          string               `json:"description"`
	Enum                 []string             `json:"enum"`
}

func decodeInputSchema(t *testing.T, toolName string, inputSchema any) rawInputSchema {
	t.Helper()
	raw, err := json.Marshal(inputSchema)
	if err != nil {
		t.Fatalf("marshaling input schema of %s: %v", toolName, err)
	}
	var schema rawInputSchema
	decodeStrict(t, raw, &schema)
	if schema.Type != "object" {
		t.Fatalf("input schema of %s has type %q, want object", toolName, schema.Type)
	}
	return schema
}

func resolveRawSchema(t *testing.T, path string, schema rawSchema, defs map[string]rawSchema) rawSchema {
	t.Helper()
	for rounds := 0; schema.Ref != ""; rounds++ {
		if rounds > 8 {
			t.Fatalf("schema ref loop at %s: %q", path, schema.Ref)
		}
		name, ok := strings.CutPrefix(schema.Ref, "#/$defs/")
		if !ok {
			t.Fatalf("schema ref at %s points outside #/$defs: %q", path, schema.Ref)
		}
		target, exists := defs[name]
		if !exists {
			t.Fatalf("schema ref at %s names missing definition %q", path, name)
		}
		schema = target
	}
	return schema
}

func checkObjectSchema(t *testing.T, path string, schema rawSchema, expect objectExpect, defs map[string]rawSchema) {
	t.Helper()
	schema = resolveRawSchema(t, path, schema, defs)
	if schema.Type != "object" {
		t.Fatalf("schema at %s has type %q, want object", path, schema.Type)
	}
	gotProps := sortedKeys(schema.Properties)
	wantProps := append([]string(nil), expect.Properties...)
	slices.Sort(wantProps)
	if !slices.Equal(gotProps, wantProps) {
		t.Fatalf("schema at %s has properties %v, want %v", path, gotProps, wantProps)
	}
	gotRequired := append([]string(nil), schema.Required...)
	slices.Sort(gotRequired)
	wantRequired := append([]string(nil), expect.Required...)
	slices.Sort(wantRequired)
	if !slices.Equal(gotRequired, wantRequired) {
		t.Fatalf("schema at %s has required %v, want %v", path, gotRequired, wantRequired)
	}
	for _, name := range sortedKeys(expect.Children) {
		childSchema, ok := schema.Properties[name]
		if !ok {
			t.Fatalf("schema at %s has no property %q", path, name)
		}
		resolved := resolveRawSchema(t, path+"."+name, childSchema, defs)
		if resolved.Type == "array" {
			if resolved.Items == nil {
				t.Fatalf("schema at %s.%s is an array without items", path, name)
			}
			resolved = resolveRawSchema(t, path+"."+name+"[]", *resolved.Items, defs)
		}
		checkObjectSchema(t, path+"."+name, resolved, *expect.Children[name], defs)
	}
}

// TestToolsAndSessionHeaders checks the tool catalog and session identification requirements.
func TestToolsAndSessionHeaders(t *testing.T) {
	h := startHarness(t)
	tools := listTools(t, h)
	t.Run("tool-list-and-parameters", func(t *testing.T) {
		checkToolListSchemas(t, tools)
	})
	t.Run("REQ-session-003", func(t *testing.T) {
		checkSessionHeaderRejections(t, h, tools)
	})
	t.Run("REQ-session-004-unregistered", func(t *testing.T) {
		checkUnregisteredSession(t, h, tools)
	})
}

// checkToolListSchemas checks the tool list names, parameters and required fields.
func checkToolListSchemas(t *testing.T, tools []*mcp.Tool) {
	t.Helper()
	actual := make(map[string]any, len(tools))
	for _, tool := range tools {
		if _, duplicate := actual[tool.Name]; duplicate {
			t.Fatalf("tools/list returned duplicate tool %q", tool.Name)
		}
		actual[tool.Name] = tool.InputSchema
	}
	gotNames := sortedKeys(actual)
	wantNames := sortedKeys(expectedToolSchemas)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tools/list names = %v, want %v", gotNames, wantNames)
	}
	for _, name := range wantNames {
		t.Run(name, func(t *testing.T) {
			schema := decodeInputSchema(t, name, actual[name])
			expect := expectedToolSchemas[name]
			root := rawSchema{
				Type:       schema.Type,
				Properties: schema.Properties,
				Required:   schema.Required,
			}
			checkObjectSchema(t, name, root, expect, schema.Defs)
		})
	}
}
