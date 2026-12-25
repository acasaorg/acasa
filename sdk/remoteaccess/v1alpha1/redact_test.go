// SPDX-License-Identifier: Apache-2.0

package remoteaccessv1alpha1_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const hidden = "hunter2"

// fill puts the secret into every field that the contract marks, also in the
// messages inside, and says whether there was one.
func fill(m protoreflect.Message) bool {
	found := false
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		options, _ := f.Options().(*descriptorpb.FieldOptions)
		switch {
		case options.GetDebugRedact():
			m.Set(f, protoreflect.ValueOfString(hidden))
			found = true
		case f.IsList() && f.Message() != nil:
			list := m.Mutable(f).List()
			element := list.NewElement()
			if fill(element.Message()) {
				list.Append(element)
				found = true
			}
		}
	}
	return found
}

// A new message with a secret fails here until it is in redact.go too.
func TestSecretsAreNeverPrinted(t *testing.T) {
	messages := v1alpha1.File_acasa_remote_access_v1alpha1_remote_access_proto.Messages()
	checked := 0
	for i := range messages.Len() {
		name := messages.Get(i).FullName()
		kind, err := protoregistry.GlobalTypes.FindMessageByName(name)
		if err != nil {
			t.Fatal(err)
		}
		m := kind.New()
		if !fill(m) {
			continue
		}
		checked++
		message := m.Interface()
		var logs bytes.Buffer
		slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "message", message)
		slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "message", message, "list", []proto.Message{message})
		outputs := map[string]string{"slog": logs.String(), "error": fmt.Errorf("failed: %v", message).Error()}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			outputs[verb] = fmt.Sprintf(verb, message)
			outputs[verb+" in a list"] = fmt.Sprintf(verb, []proto.Message{message})
		}
		for how, text := range outputs {
			if strings.Contains(text, hidden) || strings.Contains(text, fmt.Sprintf("%x", hidden)) {
				t.Errorf("%s shows the secret of %s: %s", how, name, text)
			}
		}
	}
	if checked < 5 {
		t.Fatalf("only %d messages with a secret were found", checked)
	}
}
