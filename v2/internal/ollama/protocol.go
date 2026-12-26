package ollama

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type tagsResponse struct {
	Models []tagModel `json:"models"`
}

type tagModel struct {
	Name string `json:"name"`
}

type chatResponse struct {
	Message chatMessage `json:"message"`
	Done    bool        `json:"done"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Grounded Ask generation is deliberately separate from the default assistant
// path. An omitted done_reason remains compatible with older Ollama responses.
type groundedChatResponse struct {
	chatResponse
	DoneReason string
}

func (response *groundedChatResponse) UnmarshalJSON(data []byte) error {
	if err := rejectKnownFieldAliases(data, "done_reason"); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &response.chatResponse); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if raw, exists := fields["done_reason"]; exists {
		return json.Unmarshal(raw, &response.DoneReason)
	}
	return nil
}

type groundedOptions struct {
	Temperature float64 `json:"temperature"`
	Seed        int     `json:"seed"`
	NumPredict  int     `json:"num_predict"`
}

func (response *tagsResponse) UnmarshalJSON(data []byte) error {
	if err := rejectKnownFieldAliases(data, "models"); err != nil {
		return err
	}
	type wireTagsResponse tagsResponse
	return json.Unmarshal(data, (*wireTagsResponse)(response))
}

func (model *tagModel) UnmarshalJSON(data []byte) error {
	if err := rejectKnownFieldAliases(data, "name"); err != nil {
		return err
	}
	type wireTagModel tagModel
	return json.Unmarshal(data, (*wireTagModel)(model))
}

func (response *chatResponse) UnmarshalJSON(data []byte) error {
	if err := rejectKnownFieldAliases(data, "message", "done"); err != nil {
		return err
	}
	type wireChatResponse chatResponse
	return json.Unmarshal(data, (*wireChatResponse)(response))
}

func (message *chatMessage) UnmarshalJSON(data []byte) error {
	if err := rejectKnownFieldAliases(data, "role", "content"); err != nil {
		return err
	}
	type wireChatMessage chatMessage
	return json.Unmarshal(data, (*wireChatMessage)(message))
}

func rejectDuplicateJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	budget := &jsonScanBudget{}
	if err := scanJSONValue(decoder, 0, budget); err != nil {
		return err
	}
	if _, err := budget.nextToken(decoder); !errors.Is(err, io.EOF) {
		return errors.New("JSON response has trailing data")
	}
	return nil
}

type jsonScanBudget struct {
	tokens int
	keys   int
	items  int
}

func (budget *jsonScanBudget) nextToken(decoder *json.Decoder) (json.Token, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	budget.tokens++
	if budget.tokens > maxJSONTokens {
		return nil, errors.New("JSON response exceeds token limit")
	}
	return token, nil
}

func (budget *jsonScanBudget) addKey() error {
	budget.keys++
	if budget.keys > maxJSONKeys {
		return errors.New("JSON response exceeds object key limit")
	}
	return nil
}

func (budget *jsonScanBudget) addItem() error {
	budget.items++
	if budget.items > maxJSONItems {
		return errors.New("JSON response exceeds array item limit")
	}
	return nil
}

func scanJSONValue(decoder *json.Decoder, depth int, budget *jsonScanBudget) error {
	token, err := budget.nextToken(decoder)
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	if depth >= maxJSONNestingDepth {
		return errors.New("JSON response exceeds nesting limit")
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := budget.nextToken(decoder)
			if err != nil {
				return err
			}
			if err := budget.addKey(); err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("JSON object key is not text")
			}
			if _, duplicate := seen[key]; duplicate {
				return errors.New("JSON response contains a duplicate object key")
			}
			seen[key] = struct{}{}
			if err := scanJSONValue(decoder, depth+1, budget); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := budget.addItem(); err != nil {
				return err
			}
			if err := scanJSONValue(decoder, depth+1, budget); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	closing, err := budget.nextToken(decoder)
	if err != nil {
		return err
	}
	if delimiter == '{' && closing != json.Delim('}') || delimiter == '[' && closing != json.Delim(']') {
		return errors.New("mismatched JSON delimiter")
	}
	return nil
}

func rejectKnownFieldAliases(data []byte, knownFields ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for field := range fields {
		for _, known := range knownFields {
			if field != known && strings.EqualFold(field, known) {
				return errors.New("JSON response contains a mis-cased known field")
			}
		}
	}
	return nil
}
