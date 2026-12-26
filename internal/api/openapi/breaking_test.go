package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleOpenAPI = `{
  "components": {
    "schemas": {
      "Account": {
        "type": "object",
        "required": ["id", "name"],
        "properties": {
          "id": {"type": "string"},
          "name": {"type": "string"},
          "role": {"type": "string"}
        }
      },
      "CreateInput": {
        "type": "object",
        "required": ["name"],
        "properties": {
          "name": {"type": "string"},
          "note": {"type": "string"}
        }
      }
    }
  },
  "paths": {
    "/api/v1/accounts": {
      "get": {
        "operationId": "list-accounts",
        "parameters": [
          {"in": "query", "name": "limit", "required": false, "schema": {"type": "integer", "format": "int64"}}
        ],
        "responses": {
          "200": {
            "content": {
              "application/json": {
                "schema": {
                  "type": "array",
                  "items": {"$ref": "#/components/schemas/Account"}
                }
              }
            }
          }
        }
      },
      "post": {
        "operationId": "create-account",
        "requestBody": {
          "required": true,
          "content": {
            "application/json": {
              "schema": {"$ref": "#/components/schemas/CreateInput"}
            }
          }
        },
        "responses": {
          "201": {
            "content": {
              "application/json": {
                "schema": {"$ref": "#/components/schemas/Account"}
              }
            }
          }
        }
      }
    }
  }
}`

func TestCheckOpenAPIBreakingAdditiveChangesPass(t *testing.T) {
	newer := `{
  "components": {
    "schemas": {
      "Account": {
        "type": "object",
        "required": ["id", "name"],
        "properties": {
          "id": {"type": "string"},
          "name": {"type": "string"},
          "role": {"type": "string"},
          "email": {"type": "string"}
        }
      },
      "CreateInput": {
        "type": "object",
        "required": ["name"],
        "properties": {
          "name": {"type": "string"},
          "note": {"type": ["string", "null"]},
          "label": {"type": "string"}
        }
      }
    }
  },
  "paths": {
    "/api/v1/accounts": {
      "get": {
        "operationId": "list-accounts",
        "parameters": [
          {"in": "query", "name": "limit", "required": false, "schema": {"type": "integer", "format": "int64"}},
          {"in": "query", "name": "cursor", "required": false, "schema": {"type": "string"}}
        ],
        "responses": {
          "200": {
            "content": {
              "application/json": {
                "schema": {
                  "type": "array",
                  "items": {"$ref": "#/components/schemas/Account"}
                }
              }
            }
          }
        }
      },
      "post": {
        "operationId": "create-account",
        "requestBody": {
          "required": true,
          "content": {
            "application/json": {
              "schema": {"$ref": "#/components/schemas/CreateInput"}
            }
          }
        },
        "responses": {
          "201": {
            "content": {
              "application/json": {
                "schema": {"$ref": "#/components/schemas/Account"}
              }
            }
          }
        }
      }
    },
    "/api/v1/health": {
      "get": {
        "operationId": "health",
        "responses": {"200": {}}
      }
    }
  }
}`
	issues, err := checkOpenAPIBreaking([]byte(sampleOpenAPI), []byte(newer))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected no breaking issues, got: %v", issues)
	}
}

func TestCheckOpenAPIBreakingDetectsViolations(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(string) string
		wantSub string
	}{
		{
			name:    "removed path",
			mutate:  func(s string) string { return strings.Replace(s, `"/api/v1/accounts"`, `"/api/v1/users"`, 1) },
			wantSub: "path /api/v1/accounts was removed",
		},
		{
			name:    "renamed operationId",
			mutate:  func(s string) string { return strings.Replace(s, `"list-accounts"`, `"get-accounts"`, 1) },
			wantSub: "operationId changed",
		},
		{
			name: "removed response property",
			mutate: func(s string) string {
				return strings.Replace(s, `"role": {"type": "string"}`, `"kind": {"type": "string"}`, 1)
			},
			wantSub: ".role: property was removed",
		},
		{
			name: "required response property became optional",
			mutate: func(s string) string {
				return strings.Replace(s, `"required": ["id", "name"]`, `"required": ["id"]`, 1)
			},
			wantSub: ".name: required response property became optional",
		},
		{
			name: "optional request property became required",
			mutate: func(s string) string {
				return strings.Replace(s, `"required": ["name"]`, `"required": ["name", "note"]`, 1)
			},
			wantSub: ".note: request property became required",
		},
		{
			name: "response field became nullable",
			mutate: func(s string) string {
				return strings.Replace(s, `"role": {"type": "string"}`, `"role": {"type": ["string", "null"]}`, 1)
			},
			wantSub: "response type changed",
		},
		{
			name:    "parameter became required",
			mutate:  func(s string) string { return strings.Replace(s, `"required": false`, `"required": true`, 1) },
			wantSub: `query parameter "limit" became required`,
		},
		{
			name:    "parameter format changed",
			mutate:  func(s string) string { return strings.Replace(s, `"format": "int64"`, `"format": "int32"`, 1) },
			wantSub: `format changed from "int64" to "int32"`,
		},
		{
			name:    "request body removed",
			mutate:  func(s string) string { return strings.Replace(s, `"requestBody":`, `"x-removedBody":`, 1) },
			wantSub: "request body was removed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := checkOpenAPIBreaking([]byte(sampleOpenAPI), []byte(tc.mutate(sampleOpenAPI)))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			joined := strings.Join(issues, "\n")
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("issues = %q, want substring %q", joined, tc.wantSub)
			}
		})
	}
}

func TestCheckOpenAPIBreakingExtraSchemas(t *testing.T) {
	t.Run("default Problem response field removed", func(t *testing.T) {
		oldSpec := `{"components":{"schemas":{"Problem":{"type":"object","required":["code"],"properties":{"code":{"type":"string"},"details":{"type":"object","additionalProperties":{"type":"string"}}}}}},"paths":{"/api/v1/x":{"get":{"responses":{"200":{},"default":{"content":{"application/problem+json":{"schema":{"$ref":"#/components/schemas/Problem"}}}}}}}}}`
		newSpec := strings.Replace(oldSpec, `"code":{"type":"string"},`, "", 1)
		issues, err := checkOpenAPIBreaking([]byte(oldSpec), []byte(newSpec))
		if err != nil || !strings.Contains(strings.Join(issues, "\n"), ".code: property was removed") {
			t.Fatalf("issues=%v err=%v", issues, err)
		}
	})

	t.Run("response enum widened or removed", func(t *testing.T) {
		oldSpec := `{"paths":{"/api/v1/h":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"status":{"type":"string","enum":["ok"]}}}}}}}}}}}`
		gained := strings.Replace(oldSpec, `["ok"]`, `["ok","warn"]`, 1)
		removed := strings.Replace(oldSpec, `,"enum":["ok"]`, "", 1)
		if issues, err := checkOpenAPIBreaking([]byte(oldSpec), []byte(gained)); err != nil || !strings.Contains(strings.Join(issues, "\n"), "response enum gained value") {
			t.Fatalf("gained: issues=%v err=%v", issues, err)
		}
		if issues, err := checkOpenAPIBreaking([]byte(oldSpec), []byte(removed)); err != nil || !strings.Contains(strings.Join(issues, "\n"), "response enum restriction was removed") {
			t.Fatalf("removed: issues=%v err=%v", issues, err)
		}
	})

	t.Run("additionalProperties map schema changed", func(t *testing.T) {
		oldSpec := `{"paths":{"/api/v1/m":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","additionalProperties":{"type":"string"}}}}}}}}}}`
		newSpec := strings.Replace(oldSpec, `"additionalProperties":{"type":"string"}`, `"additionalProperties":{"type":"integer"}`, 1)
		if issues, err := checkOpenAPIBreaking([]byte(oldSpec), []byte(newSpec)); err != nil || !strings.Contains(strings.Join(issues, "\n"), "response type changed") {
			t.Fatalf("issues=%v err=%v", issues, err)
		}
	})

	t.Run("recursive schema ref terminates cleanly", func(t *testing.T) {
		rec := `{"components":{"schemas":{"Node":{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Node"}}}}},"paths":{"/api/v1/n":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node"}}}}}}}}}`
		if issues, err := checkOpenAPIBreaking([]byte(rec), []byte(rec)); err != nil || len(issues) != 0 {
			t.Fatalf("issues=%v err=%v", issues, err)
		}
	})

	t.Run("anyOf response gains null branch", func(t *testing.T) {
		oldSpec := `{"paths":{"/api/v1/a":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"anyOf":[{"type":"string"}]}}}}}}}}}`
		newSpec := strings.Replace(oldSpec, `[{"type":"string"}]`, `[{"type":"string"},{"type":"null"}]`, 1)
		if issues, err := checkOpenAPIBreaking([]byte(oldSpec), []byte(newSpec)); err != nil || !strings.Contains(strings.Join(issues, "\n"), "response anyOf gained branches") {
			t.Fatalf("issues=%v err=%v", issues, err)
		}
	})
}

func TestCommittedOpenAPIIsSelfCompatible(t *testing.T) {
	path := filepath.Join("..", "..", "..", "api", "openapi.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	issues, err := checkOpenAPIBreaking(data, data)
	if err != nil {
		t.Fatalf("check self: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("self-check reported issues: %v", issues)
	}
}
