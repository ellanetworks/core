// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

const (
	pageOctets         = 82
	maxPages           = 15
	gsm7SeptetsPerPage = pageOctets * 8 / 7
	ucs2UnitsPerPage   = pageOctets / 2
	gsm7CarriageReturn = 0x0d
	gsm7Escape         = 0x1b
	DataCodingGSM7     = 0x0f
	DataCodingUCS2     = 0x48
	MaxGSM7Characters  = gsm7SeptetsPerPage * maxPages
	MaxUCS2Characters  = ucs2UnitsPerPage * maxPages
)

var (
	ErrTextTooLong          = errors.New("text does not fit in 15 pages")
	ErrUnsupportedCharacter = errors.New("unsupported character")
)

var gsm7Basic = map[rune]byte{
	'@': 0x00, '£': 0x01, '$': 0x02, '¥': 0x03, 'è': 0x04, 'é': 0x05, 'ù': 0x06, 'ì': 0x07,
	'ò': 0x08, 'Ç': 0x09, '\n': 0x0a, 'Ø': 0x0b, 'ø': 0x0c, '\r': 0x0d, 'Å': 0x0e, 'å': 0x0f,
	'Δ': 0x10, '_': 0x11, 'Φ': 0x12, 'Γ': 0x13, 'Λ': 0x14, 'Ω': 0x15, 'Π': 0x16, 'Ψ': 0x17,
	'Σ': 0x18, 'Θ': 0x19, 'Ξ': 0x1a, 'Æ': 0x1c, 'æ': 0x1d, 'ß': 0x1e, 'É': 0x1f,
	' ': 0x20, '!': 0x21, '"': 0x22, '#': 0x23, '¤': 0x24, '%': 0x25, '&': 0x26, '\'': 0x27,
	'(': 0x28, ')': 0x29, '*': 0x2a, '+': 0x2b, ',': 0x2c, '-': 0x2d, '.': 0x2e, '/': 0x2f,
	':': 0x3a, ';': 0x3b, '<': 0x3c, '=': 0x3d, '>': 0x3e, '?': 0x3f,
	'¡': 0x40, 'Ä': 0x5b, 'Ö': 0x5c, 'Ñ': 0x5d, 'Ü': 0x5e, '§': 0x5f,
	'¿': 0x60, 'ä': 0x7b, 'ö': 0x7c, 'ñ': 0x7d, 'ü': 0x7e, 'à': 0x7f,
}

var gsm7Extension = map[rune]byte{
	'\f': 0x0a, '^': 0x14, '{': 0x28, '}': 0x29, '\\': 0x2f, '[': 0x3c, '~': 0x3d, ']': 0x3e, '|': 0x40, '€': 0x65,
}

func init() {
	for c := '0'; c <= '9'; c++ {
		gsm7Basic[c] = byte(0x30 + c - '0')
	}

	for c := 'A'; c <= 'Z'; c++ {
		gsm7Basic[c] = byte(0x41 + c - 'A')
	}

	for c := 'a'; c <= 'z'; c++ {
		gsm7Basic[c] = byte(0x61 + c - 'a')
	}
}

type Content struct {
	DataCodingScheme byte
	CBData           []byte
}

func EncodeText(text string) (Content, error) {
	if septets, ok := gsm7Characters(text); ok {
		pages, err := paginate(septets, gsm7SeptetsPerPage)
		if err != nil {
			return Content{}, fmt.Errorf("%w: at most %d GSM 7-bit characters", err, MaxGSM7Characters)
		}

		return Content{DataCodingScheme: DataCodingGSM7, CBData: cbData(pages, packGSM7Page)}, nil
	}

	units, err := ucs2Characters(text)
	if err != nil {
		return Content{}, err
	}

	pages, err := paginate(units, ucs2UnitsPerPage)
	if err != nil {
		return Content{}, fmt.Errorf("%w: at most %d UCS-2 characters", err, MaxUCS2Characters)
	}

	return Content{DataCodingScheme: DataCodingUCS2, CBData: cbData(pages, packUCS2Page)}, nil
}

func gsm7Characters(text string) ([][]uint16, bool) {
	out := make([][]uint16, 0, len(text))

	for _, r := range text {
		if b, ok := gsm7Basic[r]; ok {
			out = append(out, []uint16{uint16(b)})
			continue
		}

		if b, ok := gsm7Extension[r]; ok {
			out = append(out, []uint16{gsm7Escape, uint16(b)})
			continue
		}

		return nil, false
	}

	return out, true
}

func ucs2Characters(text string) ([][]uint16, error) {
	if !utf8.ValidString(text) {
		return nil, ErrUnsupportedCharacter
	}

	out := make([][]uint16, 0, len(text))

	for _, r := range text {
		if r > 0xffff {
			return nil, fmt.Errorf("%w: %q is outside the UCS-2 character set", ErrUnsupportedCharacter, r)
		}

		out = append(out, []uint16{uint16(r)})
	}

	return out, nil
}

func paginate(chars [][]uint16, unitsPerPage int) ([][]uint16, error) {
	pages := [][]uint16{{}}

	for _, c := range chars {
		last := len(pages) - 1
		if len(pages[last])+len(c) > unitsPerPage {
			pages = append(pages, []uint16{})
			last++
		}

		pages[last] = append(pages[last], c...)
	}

	if len(pages) > maxPages {
		return nil, ErrTextTooLong
	}

	return pages, nil
}

func cbData(pages [][]uint16, pack func([]uint16) ([pageOctets]byte, byte)) []byte {
	out := make([]byte, 0, 1+len(pages)*(pageOctets+1))
	out = append(out, byte(len(pages)))

	for _, p := range pages {
		page, length := pack(p)
		out = append(out, page[:]...)
		out = append(out, length)
	}

	return out
}

func packGSM7Page(septets []uint16) ([pageOctets]byte, byte) {
	var page [pageOctets]byte

	length := byte((len(septets)*7 + 7) / 8)

	padded := make([]uint16, gsm7SeptetsPerPage)
	copy(padded, septets)

	for i := len(septets); i < gsm7SeptetsPerPage; i++ {
		padded[i] = gsm7CarriageReturn
	}

	for i, s := range padded {
		bit := i * 7
		pos, off := bit/8, bit%8

		page[pos] |= byte(s << off)
		if off > 1 {
			page[pos+1] |= byte(s >> (8 - off))
		}
	}

	return page, length
}

func packUCS2Page(units []uint16) ([pageOctets]byte, byte) {
	var page [pageOctets]byte

	for i := range ucs2UnitsPerPage {
		u := uint16(gsm7CarriageReturn)
		if i < len(units) {
			u = units[i]
		}

		page[2*i] = byte(u >> 8)
		page[2*i+1] = byte(u)
	}

	return page, byte(2 * len(units))
}
