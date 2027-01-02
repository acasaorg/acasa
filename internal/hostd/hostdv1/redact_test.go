package hostdv1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

const secret = "seven-quiet-windows"

// Goes through every message and every field, so a field marked with debug_redact can't
// be forgotten. A secret that nobody marked is not found.
func TestPrintingAMessageHidesItsSecrets(t *testing.T) {
	found := 0
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		if mt.Descriptor().ParentFile().Package() != File_acasa_hostd_v1_hostd_proto.Package() {
			return true
		}
		fields := mt.Descriptor().Fields()
		for j := range fields.Len() {
			// One field at a time, because only one of a oneof can be set.
			m := mt.New()
			if !fill(m, fields.Get(j)) {
				continue
			}
			found++
			x := m.Interface()
			var log bytes.Buffer
			slog.New(slog.NewTextHandler(&log, nil)).Info("x", "message", x)
			slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "message", x)
			asJSON, err := json.Marshal(x)
			if err != nil {
				t.Fatal(err)
			}
			for how, text := range map[string]string{
				"%v": fmt.Sprintf("%v", x), "%+v": fmt.Sprintf("%+v", x), "%#v": fmt.Sprintf("%#v", x),
				"%s": fmt.Sprintf("%s", x), "%q": fmt.Sprintf("%q", x), "slog": log.String(), "json": string(asJSON),
			} {
				if strings.Contains(text, secret) {
					t.Errorf("%s of %s shows a secret of %s", how, mt.Descriptor().Name(), fields.Get(j).Name())
				}
			}
			if !holds(m, fields.Get(j)) {
				t.Errorf("printing %s changed the message itself", mt.Descriptor().Name())
			}
		}
		return true
	})
	// Eight marked with debug_redact, and five that hold a message with one. Change
	// this number only for a new or removed secret, never for a lost mark.
	if found != 13 {
		t.Fatalf("%d fields with a secret were found, want 13", found)
	}
}

// fill sets the secrets in or below a field, and says whether there are any.
func fill(m protoreflect.Message, f protoreflect.FieldDescriptor) (found bool) {
	if o, _ := f.Options().(*descriptorpb.FieldOptions); o.GetDebugRedact() {
		m.Set(f, protoreflect.ValueOfString(secret))
		return true
	}
	if f.Message() == nil || f.IsMap() && f.MapValue().Message() == nil {
		return false
	}
	var child protoreflect.Message
	switch {
	case f.IsMap():
		child = m.Mutable(f).Map().Mutable(f.MapKey().Default().MapKey()).Message()
	case f.IsList():
		child = m.Mutable(f).List().AppendMutable().Message()
	default:
		child = m.Mutable(f).Message()
	}
	for i := range child.Descriptor().Fields().Len() {
		found = fill(child, child.Descriptor().Fields().Get(i)) || found
	}
	return found
}

// holds looks for the secret in the text that still shows everything.
func holds(m protoreflect.Message, f protoreflect.FieldDescriptor) bool {
	text, _ := m.Interface().(interface{ String() string })
	return m.Has(f) && strings.Contains(text.String(), secret)
}
