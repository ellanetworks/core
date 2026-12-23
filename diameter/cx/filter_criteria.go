// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package cx

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const ifcElement = "InitialFilterCriteria"

func MarshalInitialFilterCriteria(criteria []InitialFilterCriteria) ([]byte, error) {
	var buf bytes.Buffer

	for _, c := range criteria {
		if err := c.Validate(); err != nil {
			return nil, err
		}

		w := c.wire()
		w.Priority = nil

		if err := encodeIFC(&buf, w); err != nil {
			return nil, err
		}

		buf.WriteByte('\n')
	}

	return buf.Bytes(), nil
}

func ParseInitialFilterCriteria(b []byte) ([]InitialFilterCriteria, error) {
	d := xml.NewDecoder(bytes.NewReader(b))

	var (
		criteria     []InitialFilterCriteria
		withPriority int
	)

	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidUserData, err)
		}

		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, userDataError("text outside %s", ifcElement)
			}
		case xml.StartElement:
			if t.Name.Local != ifcElement {
				return nil, userDataError("<%s> where <%s> was expected", t.Name.Local, ifcElement)
			}

			n := len(criteria) + 1

			c, hasPriority, err := decodeIFC(d, t)
			if err != nil {
				return nil, fmt.Errorf("criterion %d: %w", n, err)
			}

			if hasPriority {
				if c.Priority < 0 {
					return nil, fmt.Errorf("criterion %d: %w", n, userDataError("Priority %d", c.Priority))
				}

				withPriority++
			}

			criteria = append(criteria, c)
		default:
			return nil, userDataError("unexpected %T", t)
		}
	}

	if withPriority != 0 && withPriority != len(criteria) {
		return nil, userDataError("set Priority on every criterion or on none")
	}

	if withPriority != 0 {
		slices.SortStableFunc(criteria, func(a, b InitialFilterCriteria) int { return int(a.Priority) - int(b.Priority) })

		for i := 1; i < len(criteria); i++ {
			if criteria[i].Priority == criteria[i-1].Priority {
				return nil, userDataError("Priority %d is set on two criteria", criteria[i].Priority)
			}
		}
	}

	for i := range criteria {
		criteria[i].Priority = int32(i)

		if err := criteria[i].Validate(); err != nil {
			return nil, fmt.Errorf("criterion %d: %w", i+1, err)
		}
	}

	return criteria, nil
}

func decodeIFC(d *xml.Decoder, start xml.StartElement) (InitialFilterCriteria, bool, error) {
	toks := []xml.Token{start.Copy()}
	depth := 1

	for depth > 0 {
		tok, err := d.Token()
		if err != nil {
			return InitialFilterCriteria{}, false, fmt.Errorf("%w: %w", ErrInvalidUserData, err)
		}

		switch tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}

		toks = append(toks, xml.CopyToken(tok))
	}

	var w xmlInitialFilterCriteria

	if err := xml.NewTokenDecoder(&tokenList{toks: toks}).Decode(&w); err != nil {
		return InitialFilterCriteria{}, false, fmt.Errorf("%w: %w", ErrInvalidUserData, err)
	}

	hasPriority := w.Priority != nil
	if !hasPriority {
		w.Priority = new(int32)
	}

	c, err := w.model()
	if err != nil {
		return InitialFilterCriteria{}, false, err
	}

	canonical := c.wire()
	if !hasPriority {
		canonical.Priority = nil
	}

	var buf bytes.Buffer
	if err := encodeIFC(&buf, canonical); err != nil {
		return InitialFilterCriteria{}, false, err
	}

	known, err := elementPaths(xml.NewDecoder(&buf))
	if err != nil {
		return InitialFilterCriteria{}, false, err
	}

	given, err := elementPaths(xml.NewTokenDecoder(&tokenList{toks: toks}))
	if err != nil {
		return InitialFilterCriteria{}, false, err
	}

	next := 0

	for _, p := range given {
		for next < len(known) && known[next] != p {
			next++
		}

		if next == len(known) {
			return InitialFilterCriteria{}, false, userDataError("unexpected <%s>, or it is out of order or repeated", p)
		}

		next++
	}

	return c, hasPriority, nil
}

func encodeIFC(buf *bytes.Buffer, w xmlInitialFilterCriteria) error {
	enc := xml.NewEncoder(buf)
	enc.Indent("", "  ")

	if err := enc.EncodeElement(w, xml.StartElement{Name: xml.Name{Local: ifcElement}}); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidUserData, err)
	}

	return enc.Close()
}

func elementPaths(d *xml.Decoder) ([]string, error) {
	var (
		stack []string
		paths []string
	)

	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return paths, nil
		}

		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidUserData, err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			if len(stack) > 1 {
				paths = append(paths, strings.Join(stack[1:], "/"))
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}
}

type tokenList struct {
	toks []xml.Token
	next int
}

func (l *tokenList) Token() (xml.Token, error) {
	if l.next == len(l.toks) {
		return nil, io.EOF
	}

	tok := l.toks[l.next]
	l.next++

	return tok, nil
}
