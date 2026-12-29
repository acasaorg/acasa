// SPDX-License-Identifier: AGPL-3.0-or-later

// Package remoteaccessv1alpha1 is the generated contract between acasad and a
// remote access provider.
package remoteaccessv1alpha1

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
// every message with a secret needs the three methods below, or fmt and slog
// print it. A test finds the messages that lack them. String and protojson
// still show everything.

// Format hides the token from fmt.
func (x *SetGatewayTokenRequest) Format(f fmt.State, _ rune) { format(f, x) }

// LogValue hides the token from slog.
func (x *SetGatewayTokenRequest) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the token from encoding/json.
func (x *SetGatewayTokenRequest) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the settings from fmt.
func (x *ConnectRequest) Format(f fmt.State, _ rune) { format(f, x) }

// LogValue hides the settings from slog.
func (x *ConnectRequest) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the settings from encoding/json.
func (x *ConnectRequest) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the sign-in links from fmt.
func (x *WatchStatusResponse) Format(f fmt.State, _ rune) { format(f, x) }

// LogValue hides the sign-in links from slog.
func (x *WatchStatusResponse) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the sign-in links from encoding/json.
func (x *WatchStatusResponse) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the sign-in link from fmt.
func (x *Publication) Format(f fmt.State, _ rune) { format(f, x) }

// LogValue hides the sign-in link from slog.
func (x *Publication) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the sign-in link from encoding/json.
func (x *Publication) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

// Format hides the private key of the device from fmt.
func (x *MakeDeviceResponse) Format(f fmt.State, _ rune) { format(f, x) }

// LogValue hides the private key of the device from slog.
func (x *MakeDeviceResponse) LogValue() slog.Value { return slog.StringValue(redacted(x)) }

// MarshalJSON hides the private key of the device from encoding/json.
func (x *MakeDeviceResponse) MarshalJSON() ([]byte, error) { return json.Marshal(redacted(x)) }

type message interface {
	proto.Message
	String() string
}

func format(w io.Writer, m message) { _, _ = io.WriteString(w, redacted(m)) }

func redacted[M message](m M) string {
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
			if f.Kind() == protoreflect.StringKind && !f.IsList() {
				m.Set(f, protoreflect.ValueOfString("[secret]"))
			} else {
				m.Clear(f) // no room for a text
			}
		case f.IsMap():
			if f.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, value protoreflect.Value) bool {
					hide(value.Message())
					return true
				})
			}
		case f.Message() == nil:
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
