package v1

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

func decodeCanonicalStrict(raw []byte, destination any) error {
	if len(raw) == 0 || len(raw) > maxContractBytes || !utf8.Valid(raw) || bytes.Contains(raw, []byte{'\r'}) || raw[len(raw)-1] != '\n' {
		return errors.New("document must be bounded UTF-8 with LF and one final newline")
	}
	if err := rejectDuplicateJSON(raw); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	var generic any
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&generic); err != nil {
		return err
	}
	canonical, err := json.MarshalIndent(generic, "", "  ")
	if err != nil {
		return err
	}
	canonical = append(canonical, '\n')
	if !bytes.Equal(raw, canonical) {
		index := firstDifference(raw, canonical)
		return fmt.Errorf("document is not canonical indented JSON at byte %d (size %d, canonical %d)", index, len(raw), len(canonical))
	}
	return nil
}

func firstDifference(left, right []byte) int {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	for index := 0; index < limit; index++ {
		if left[index] != right[index] {
			return index
		}
	}
	return limit
}

type scanBudget struct{ tokens int }

func rejectDuplicateJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	budget := &scanBudget{}
	if err := scanValue(decoder, 0, budget); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

func scanValue(decoder *json.Decoder, depth int, budget *scanBudget) error {
	token, err := nextToken(decoder, budget)
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	if depth >= maxContractDepth {
		return errors.New("JSON nesting exceeds bound")
	}
	switch delimiter {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := nextToken(decoder, budget)
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("JSON object key is not text")
			}
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = struct{}{}
			if err := scanValue(decoder, depth+1, budget); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := scanValue(decoder, depth+1, budget); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	_, err = nextToken(decoder, budget)
	return err
}

func nextToken(decoder *json.Decoder, budget *scanBudget) (json.Token, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	budget.tokens++
	if budget.tokens > maxContractTokens {
		return nil, errors.New("JSON token count exceeds bound")
	}
	return token, nil
}
