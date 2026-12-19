// Package assistant implements Air Traffic Control's read-only AI assistant:
// the model-provider abstraction (OpenAI-compatible, Anthropic, Ollama), the
// closed read-only tool registry, prompt assembly, streaming chat orchestration
// and the HTTP API the dashboard chat panel talks to.
//
// Safety boundary: the assistant can only ever call tools that are registered
// in Registry. There is no shell tool, no Ansible tool and no free-form HTTP
// tool anywhere in this package, so a model cannot mutate host state even if it
// asks to. Everything the registry exposes reads ATC state through
// hostcache.Store or a plugin's Reader.Read.
package assistant
