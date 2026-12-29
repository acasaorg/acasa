// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccessv1alpha1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

const hidden = "hunter2"

// fill sets the secrets in or below a field, and says whether there are any. It
// returns an error for whatever hide doesn't know. Above are the messages that
// it is inside of.
func fill(m protoreflect.Message, f protoreflect.FieldDescriptor, above ...protoreflect.FullName) (found bool, err error) {
	if o, _ := f.Options().(*descriptorpb.FieldOptions); o.GetDebugRedact() {
		var secret protoreflect.Value
		switch {
		case f.IsMap():
			return false, fmt.Errorf("%s: a secret map isn't tested yet", f.FullName())
		case f.Kind() == protoreflect.StringKind:
			secret = protoreflect.ValueOfString(hidden)
		case f.Kind() == protoreflect.BytesKind:
			secret = protoreflect.ValueOfBytes([]byte(hidden))
		default:
			return false, fmt.Errorf("%s: a secret %s isn't tested yet", f.FullName(), f.Kind())
		}
		if f.IsList() {
			m.Mutable(f).List().Append(secret)
		} else {
			m.Set(f, secret)
		}
		return true, nil
	}
	inside := f.Message()
	if f.IsMap() {
		inside = f.MapValue().Message()
	}
	above = append(slices.Clone(above), m.Descriptor().FullName())
	if inside == nil || slices.Contains(above, inside.FullName()) {
		return false, nil
	}
	if inside.FullName() == "google.protobuf.Any" {
		return false, fmt.Errorf("%s: nobody knows what is in an Any", f.FullName())
	}
	var child protoreflect.Message
	switch {
	case f.IsMap():
		values := m.Mutable(f).Map()
		key := f.MapKey().Default().MapKey()
		child = values.Mutable(key).Message()
	case f.IsList():
		child = m.Mutable(f).List().AppendMutable().Message()
	default:
		child = m.Mutable(f).Message()
	}
	for i := range inside.Fields().Len() {
		more, err := fill(child, inside.Fields().Get(i), above...)
		if err != nil {
			return false, err
		}
		found = found || more
	}
	return found, nil
}

// all returns the messages, and those that are defined inside them.
func all(messages protoreflect.MessageDescriptors) (list []protoreflect.MessageDescriptor) {
	for i := range messages.Len() {
		if m := messages.Get(i); !m.IsMapEntry() {
			list = append(append(list, m), all(m.Messages())...)
		}
	}
	return list
}

// Goes through every message and every field, so a new secret can't be forgotten.
func TestSecretsAreNeverPrinted(t *testing.T) {
	found := 0
	for _, d := range all(File_acasa_remote_access_v1alpha1_remote_access_proto.Messages()) {
		kind, err := protoregistry.GlobalTypes.FindMessageByName(d.FullName())
		if err != nil {
			t.Fatal(err)
		}
		for i := range d.Fields().Len() {
			// One field at a time, because only one of a oneof can be set.
			m, f := kind.New(), d.Fields().Get(i)
			if secret, err := fill(m, f); err != nil {
				t.Fatal(err)
			} else if !secret {
				continue
			}
			found++
			printsNoSecret(t, m.Interface(), f)
			if !strings.Contains(prototext.Format(m.Interface()), hidden) {
				t.Errorf("printing %s changed the message itself", d.Name())
			}
		}
	}
	// Five of its own, and the publications in a status.
	if found < 6 {
		t.Fatalf("only %d fields with a secret were found", found)
	}
}

func printsNoSecret(t *testing.T, message proto.Message, f protoreflect.FieldDescriptor) {
	t.Helper()
	list := []proto.Message{message}
	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "message", message)
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "message", message, "list", list)
	asJSON, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{
		"slog": logs.String(), "json": string(asJSON), "error": fmt.Errorf("failed: %v", message).Error(),
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		outputs[verb] = fmt.Sprintf(verb, message)
		outputs[verb+" in a list"] = fmt.Sprintf(verb, list)
	}
	for how, text := range outputs {
		if strings.Contains(text, hidden) || strings.Contains(text, fmt.Sprintf("%x", hidden)) {
			t.Errorf("%s shows the secret in %s: %s", how, f.FullName(), text)
		}
	}
}

// The contract doesn't have all of these yet.
const otherMessages = `
name: "other.proto" package: "other" syntax: "proto3"
message_type {
  name: "Secret"
  field { name: "text" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL options { debug_redact: true } }
  field { name: "raw" number: 2 type: TYPE_BYTES label: LABEL_OPTIONAL options { debug_redact: true } }
  field { name: "texts" number: 3 type: TYPE_STRING label: LABEL_REPEATED options { debug_redact: true } }
}
message_type {
  name: "Outer"
  field { name: "single" number: 1 type: TYPE_MESSAGE type_name: ".other.Secret" label: LABEL_OPTIONAL }
  field { name: "list" number: 2 type: TYPE_MESSAGE type_name: ".other.Secret" label: LABEL_REPEATED }
  field { name: "map" number: 3 type: TYPE_MESSAGE type_name: ".other.Outer.MapEntry" label: LABEL_REPEATED }
  field { name: "inner" number: 4 type: TYPE_MESSAGE type_name: ".other.Outer.Inner" label: LABEL_OPTIONAL }
  field { name: "deep" number: 5 type: TYPE_MESSAGE type_name: ".other.Deep" label: LABEL_OPTIONAL }
  nested_type {
    name: "MapEntry" options { map_entry: true }
    field { name: "key" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL }
    field { name: "value" number: 2 type: TYPE_MESSAGE type_name: ".other.Secret" label: LABEL_OPTIONAL }
  }
  nested_type {
    name: "Inner"
    field { name: "text" number: 1 type: TYPE_STRING label: LABEL_OPTIONAL options { debug_redact: true } }
  }
}
message_type {
  name: "Deep"
  field { name: "again" number: 1 type: TYPE_MESSAGE type_name: ".other.Deep" label: LABEL_OPTIONAL }
  field { name: "single" number: 2 type: TYPE_MESSAGE type_name: ".other.Secret" label: LABEL_OPTIONAL }
}
message_type {
  name: "Unknown"
  field { name: "number" number: 1 type: TYPE_INT32 label: LABEL_OPTIONAL options { debug_redact: true } }
}`

func others(t *testing.T) protoreflect.MessageDescriptors {
	t.Helper()
	var file descriptorpb.FileDescriptorProto
	if err := prototext.Unmarshal([]byte(otherMessages), &file); err != nil {
		t.Fatal(err)
	}
	d, err := protodesc.NewFile(&file, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d.Messages()
}

func TestSecretsAreFoundAndHiddenEverywhere(t *testing.T) {
	messages := others(t)
	names := []string{}
	for _, d := range all(messages) {
		names = append(names, string(d.Name()))
		if d.Name() == "Unknown" {
			continue
		}
		for i := range d.Fields().Len() {
			f := d.Fields().Get(i)
			m := dynamicpb.NewMessage(d)
			found, err := fill(m, f)
			if err != nil {
				t.Fatal(err)
			}
			// A message in itself ends the search. Its other fields are found.
			if want := f.Name() != "again"; found != want {
				t.Errorf("a secret in %s: got %v, want %v", f.FullName(), found, want)
			}
			if text := redacted(m); strings.Contains(text, hidden) {
				t.Errorf("%s shows its secret: %s", f.FullName(), text)
			}
		}
	}
	if !slices.Contains(names, "Inner") {
		t.Errorf("a message inside another is missing: %v", names)
	}
	unknown := messages.ByName("Unknown")
	if _, err := fill(dynamicpb.NewMessage(unknown), unknown.Fields().Get(0)); err == nil {
		t.Error("a secret of a kind that isn't tested was passed over in silence")
	}
}

// A newer version of the other side may send a secret that we don't know.
func TestUnknownFieldsAreHidden(t *testing.T) {
	var raw []byte
	raw = protowire.AppendTag(raw, 1000, protowire.BytesType)
	raw = protowire.AppendString(raw, hidden)
	m := &WatchStatusResponse{Publications: []*Publication{{}}}
	m.ProtoReflect().SetUnknown(raw)
	m.GetPublications()[0].ProtoReflect().SetUnknown(raw)
	if !strings.Contains(m.String(), hidden) {
		t.Fatal("the test shows nothing")
	}
	if text := fmt.Sprint(m); strings.Contains(text, hidden) {
		t.Errorf("an unknown field is shown: %s", text)
	}
}
