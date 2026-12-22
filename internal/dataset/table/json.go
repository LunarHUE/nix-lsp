package table

import (
	"encoding/json"
	"errors"
	"io"
)

// These helpers read a published document one entry at a time, so that memory
// use does not depend on the size of the document.

// Members reads the JSON object that comes next in dec. It calls member with each
// name, and member must read the value.
func Members(dec *json.Decoder, member func(name string) error) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("not a JSON object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if err := member(tok.(string)); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

// Entry reads the next value into the struct v points to. A field of an unexpected
// type stays empty. When the value is no object at all, ok is false.
func Entry(dec *json.Decoder, v any) (ok bool, err error) {
	err = dec.Decode(v)
	var mistyped *json.UnmarshalTypeError
	if errors.As(err, &mistyped) {
		// Decode has read the whole value and names the field, if it was one.
		return mistyped.Field != "", nil
	}
	return err == nil, err
}

// End checks that nothing but white space follows in dec.
func End(dec *json.Decoder) error {
	if _, err := dec.Token(); err == nil {
		return errors.New("data after the document")
	} else if err != io.EOF {
		return err
	}
	return nil
}
