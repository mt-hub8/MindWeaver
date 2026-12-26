package rag

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func parseCitations(answer string, sourceCount int) ([]int, error) {
	if !validModelAnswer(answer) {
		return nil, ErrMalformedCitation
	}
	positions := make([]int, 0, 4)
	hasContent := false
	for index := 0; index < len(answer); {
		switch answer[index] {
		case '[':
			closeOffset := strings.IndexByte(answer[index+1:], ']')
			if closeOffset < 0 {
				return nil, ErrMalformedCitation
			}
			closeIndex := index + 1 + closeOffset
			inside := answer[index+1 : closeIndex]
			if inside == "" || len(inside) > 3 {
				return nil, ErrMalformedCitation
			}
			if len(inside) > 1 && inside[0] == '0' {
				return nil, ErrMalformedCitation
			}
			for _, character := range inside {
				if character < '0' || character > '9' {
					return nil, ErrMalformedCitation
				}
			}
			position, err := strconv.Atoi(inside)
			if err != nil || position < 1 || position > sourceCount {
				return nil, ErrForeignCitation
			}
			positions = append(positions, position)
			if len(positions) > 100 {
				return nil, ErrMalformedCitation
			}
			index = closeIndex + 1
		case ']':
			return nil, ErrMalformedCitation
		default:
			character, width := utf8.DecodeRuneInString(answer[index:])
			hasContent = hasContent || unicode.IsLetter(character) || unicode.IsNumber(character)
			index += width
		}
	}
	if len(positions) == 0 {
		return nil, ErrMissingCitation
	}
	if !hasContent {
		return nil, ErrMissingAnswerContent
	}
	return positions, nil
}

func validModelAnswer(value string) bool {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > 256<<10 || strings.TrimSpace(value) == "" {
		return false
	}
	for _, character := range value {
		if character == 0 || (unicode.IsControl(character) && character != '\t' && character != '\n') {
			return false
		}
	}
	return true
}
