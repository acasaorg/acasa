package api

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// timeLayout is the one form in which the API writes a time: UTC, always with
// milliseconds. The Swift client reads only one form, and Go's own changes with
// the value.
const timeLayout = "2006-01-02T15:04:05.000Z"

// wireFormat writes answers so that the phone apps can always read them. A list
// without a value is [], never null. A text that isn't valid UTF-8, such as an old
// file name, gets a replacement character instead of breaking the whole answer.
func wireFormat() huma.Format {
	return huma.Format{
		Marshal:   func(w io.Writer, v any) error { return json.MarshalWrite(w, v, wireOptions) },
		Unmarshal: huma.DefaultJSONFormat.Unmarshal,
	}
}

var wireOptions = json.JoinOptions(
	jsontext.AllowInvalidUTF8(true),
	json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, t time.Time) error {
		t = t.UTC()
		if t.Year() > 9999 { // a damaged file date. No client can read a longer year
			t = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
		} else if t.Year() < 1 {
			t = time.Time{}
		}
		return enc.WriteToken(jsontext.String(t.Format(timeLayout)))
	})),
)

// Description returns the API description for the clients.
//
// Huma marks every object as closed. The Swift client takes that literally and
// refuses an answer with a field it doesn't know, so an installed app would break
// whenever the server learns something new. The server itself still refuses
// unknown fields in requests.
func Description(o *huma.OpenAPI) ([]byte, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	openObjects(doc)
	return json.Marshal(doc, json.Deterministic(true), jsontext.WithIndent("  "))
}

func openObjects(v any) {
	switch v := v.(type) {
	case map[string]any:
		if v["additionalProperties"] == false {
			delete(v, "additionalProperties")
		}
		for _, child := range v {
			openObjects(child)
		}
	case []any:
		for _, child := range v {
			openObjects(child)
		}
	}
}
