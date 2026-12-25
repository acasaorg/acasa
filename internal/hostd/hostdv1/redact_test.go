package hostdv1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

const secret = "seven-quiet-windows"

// Goes through every message and every field, so a new secret can't be forgotten.
func TestPrintingAMessageHidesItsSecrets(t *testing.T) {
	found := 0
	for i := range file_acasa_hostd_v1_hostd_proto_msgTypes {
		mt := &file_acasa_hostd_v1_hostd_proto_msgTypes[i]
		if mt.Desc == nil {
			continue // the entries of a map have no type of their own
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
	}
	// Six of its own, and three messages that hold one of those.
	if found < 9 {
		t.Fatalf("only %d fields with a secret were found", found)
	}
}

// fill sets the secrets in or below a field, and says whether there are any.
func fill(m protoreflect.Message, f protoreflect.FieldDescriptor) (found bool) {
	if o, _ := f.Options().(*descriptorpb.FieldOptions); o.GetDebugRedact() {
		m.Set(f, protoreflect.ValueOfString(secret))
		return true
	}
	if f.Message() == nil || f.IsMap() {
		return false
	}
	var child protoreflect.Message
	if f.IsList() {
		child = m.Mutable(f).List().AppendMutable().Message()
	} else {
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
