// Package hostdv1 is the generated contract between acasad and acasa-hostd.
package hostdv1

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// This file is written by hand. Go's Protobuf library ignores debug_redact, so
// every message that holds a secret, also inside another message, needs the
// three methods below, or fmt, slog and encoding/json print it. A test finds the
// messages that lack them. String, prototext and
// protojson still show everything, and so does a copy (%v of *m).

// Format hides the secrets from fmt.
func (x *ClaimServerRequest) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *ClaimServerRequest) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *ClaimServerRequest) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *Admin) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *Admin) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *Admin) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *WatchAdminsResponse) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *WatchAdminsResponse) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *WatchAdminsResponse) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *SetRemoteAccess) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *SetRemoteAccess) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *SetRemoteAccess) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *AddAdmin) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *AddAdmin) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *AddAdmin) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *ChangePassword) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *ChangePassword) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *ChangePassword) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *MakePlanRequest) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *MakePlanRequest) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *MakePlanRequest) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *PasswordProof) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *PasswordProof) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *PasswordProof) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *ConfirmPlanRequest) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *ConfirmPlanRequest) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *ConfirmPlanRequest) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the secrets from fmt.
func (x *ResetAdminsResponse) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted(x)) }

// LogValue hides the secrets from slog.
func (x *ResetAdminsResponse) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the secrets from encoding/json.
func (x *ResetAdminsResponse) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

func redacted[M interface {
	proto.Message
	String() string
}](m M) string {
	c := proto.Clone(m).(M)
	hide(c.ProtoReflect())
	return c.String()
}

func hide(m protoreflect.Message) {
	if !m.IsValid() {
		return
	}
	m.SetUnknown(nil) // a newer version may have more secrets
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		options, _ := f.Options().(*descriptorpb.FieldOptions)
		switch {
		case options.GetDebugRedact():
			m.Set(f, protoreflect.ValueOfString("[secret]"))
		case f.Message() == nil:
		case f.IsMap():
			if f.MapValue().Message() == nil {
				return true
			}
			v.Map().Range(func(_ protoreflect.MapKey, v protoreflect.Value) bool {
				hide(v.Message())
				return true
			})
		case f.IsList():
			for i := range v.List().Len() {
				hide(v.List().Get(i).Message())
			}
		default:
			hide(v.Message())
		}
		return true
	})
}
