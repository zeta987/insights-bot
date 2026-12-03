package messageverify

import (
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// redactedFieldTypes marshal whole values. gotd can log requests and results
// that way, and those may carry message text or access hashes.
var redactedFieldTypes = map[zapcore.FieldType]bool{
	zapcore.ArrayMarshalerType:  true,
	zapcore.ObjectMarshalerType: true,
	zapcore.InlineMarshalerType: true,
	zapcore.BinaryType:          true,
	zapcore.ByteStringType:      true,
	zapcore.ReflectType:         true,
	zapcore.StringerType:        true,
}

// newGotdLogger returns the logger gotd writes to: warnings and errors only,
// without fields that marshal whole values.
func newGotdLogger(base *zap.Logger) *zap.Logger {
	return base.Named("mtproto").WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
		return &redactingCore{Core: core, minLevel: zapcore.WarnLevel}
	}))
}

type redactingCore struct {
	zapcore.Core

	minLevel zapcore.Level
}

func (c *redactingCore) Enabled(level zapcore.Level) bool {
	return level >= c.minLevel && c.Core.Enabled(level)
}

func (c *redactingCore) With(fields []zapcore.Field) zapcore.Core {
	return &redactingCore{Core: c.Core.With(redactFields(fields)), minLevel: c.minLevel}
}

func (c *redactingCore) Check(entry zapcore.Entry, checked *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(entry.Level) {
		return checked.AddCore(entry, c)
	}

	return checked
}

func (c *redactingCore) Write(entry zapcore.Entry, fields []zapcore.Field) error {
	return c.Core.Write(entry, redactFields(fields))
}

func redactFields(fields []zapcore.Field) []zapcore.Field {
	kept := make([]zapcore.Field, 0, len(fields))

	for _, field := range fields {
		if !redactedFieldTypes[field.Type] {
			kept = append(kept, field)
		}
	}

	return kept
}
