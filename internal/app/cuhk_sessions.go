package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type cuhkTurn struct {
	Model, Prompt, Thinking     string
	SessionKey, ConversationURL string
	Resume                      bool
	Images                      []pendingUpload
}

type cuhkConversation struct {
	mu          sync.Mutex
	URL         string     `json:"url"`
	Prefix      []string   `json:"prefix"`
	LastRequest []string   `json:"last_request"`
	LastRaw     string     `json:"last_raw"`
	LastText    string     `json:"last_text"`
	LastCalls   []ToolCall `json:"last_calls,omitempty"`
	LastOptions string     `json:"last_options"`
}

type cuhkSessions struct {
	mu    sync.Mutex
	dir   string
	items map[string]*cuhkConversation
}

func newCUHKSessions(dir string) *cuhkSessions {
	return &cuhkSessions{dir: dir, items: map[string]*cuhkConversation{}}
}

func cuhkSessionKey(r *http.Request, req cuhkChatRequest) (string, error) {
	id := ""
	for _, name := range []string{"X-Pi-Session-Id", "Session_Id", "X-Session-Affinity", "X-Session-Id"} {
		if id = r.Header.Get(name); id != "" {
			break
		}
	}
	if id == "" {
		id = req.SessionID
	}
	if id == "" {
		id = req.PromptCacheKey
	}
	if id == "" {
		return "", nil
	} // Unidentified clients retain independent request semantics.
	if len(id) > 512 || strings.ContainsAny(id, "\x00\r\n") {
		return "", errors.New("invalid session identifier")
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:]), nil
}

func (s *cuhkSessions) get(key string) (*cuhkConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.items[key]; c != nil {
		return c, nil
	}
	c := &cuhkConversation{}
	if s.dir != "" {
		raw, err := os.ReadFile(filepath.Join(s.dir, key+".json"))
		if err == nil {
			if json.Unmarshal(raw, c) != nil {
				return nil, errors.New("local session metadata is invalid; it was preserved")
			}
		} else if !os.IsNotExist(err) {
			return nil, errors.New("cannot read local session metadata")
		}
	}
	s.items[key] = c
	return c, nil
}

func (s *cuhkSessions) save(key string, c *cuhkConversation) error {
	if key == "" || s.dir == "" {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(raw)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(s.dir, key+".json"))
}

func cuhkMessageHash(message map[string]interface{}) string {
	// Ignore provider bookkeeping; normalize function JSON and null/empty content
	// so Pi's re-serialized tool calls match the assistant reply returned earlier.
	normalized := map[string]interface{}{"role": getStr(message, "role"), "content": strings.TrimSpace(contentToString(message["content"]))}
	if parts, ok := message["content"].([]interface{}); ok {
		var mediaHashes []string
		for _, part := range parts {
			p, ok := part.(map[string]interface{})
			if !ok {
				continue
			}
			var src string
			switch getStr(p, "type") {
			case "image_url":
				if iu, ok := p["image_url"].(map[string]interface{}); ok {
					src = getStr(iu, "url")
				} else {
					src = getStr(p, "image_url")
				}
			case "input_image":
				src = firstNonEmpty(getStr(p, "image_url"), getStr(p, "url"), getStr(p, "data"))
			}
			if src != "" {
				imgSum := sha256.Sum256([]byte(src))
				mediaHashes = append(mediaHashes, hex.EncodeToString(imgSum[:]))
			}
		}
		if len(mediaHashes) > 0 {
			normalized["images"] = mediaHashes
		}
	}
	for _, key := range []string{"name", "tool_call_id"} {
		if v := getStr(message, key); v != "" {
			normalized[key] = v
		}
	}
	if calls, ok := message["tool_calls"]; ok {
		raw, _ := json.Marshal(calls)
		var list []map[string]interface{}
		if json.Unmarshal(raw, &list) == nil {
			for _, call := range list {
				delete(call, "index")
				if fn, ok := call["function"].(map[string]interface{}); ok {
					if text, ok := fn["arguments"].(string); ok {
						var args interface{}
						if json.Unmarshal([]byte(text), &args) == nil {
							fn["arguments"] = args
						}
					}
				}
			}
			normalized["tool_calls"] = list
		}
	}
	raw, _ := json.Marshal(normalized)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func cuhkMessageHashes(messages []map[string]interface{}) []string {
	out := make([]string, len(messages))
	for i, m := range messages {
		out[i] = cuhkMessageHash(m)
	}
	return out
}

func cuhkHashPrefix(prefix, full []string) bool {
	if len(prefix) > len(full) {
		return false
	}
	for i, h := range prefix {
		if full[i] != h {
			return false
		}
	}
	return true
}

func cuhkRequestOptions(req cuhkChatRequest) string {
	raw, _ := json.Marshal([]interface{}{req.Model, req.ReasoningEffort, req.Tools, req.ToolChoice})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (c *cuhkConversation) delta(messages []map[string]interface{}) ([]map[string]interface{}, bool) {
	hashes := cuhkMessageHashes(messages)
	if len(c.Prefix) > 0 && cuhkHashPrefix(c.Prefix, hashes) {
		return messages[len(c.Prefix):], false
	}
	return messages, len(c.Prefix) > 0 // A compacted/edited transcript becomes a checkpoint in the same chat.
}
