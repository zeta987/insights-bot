package openai

import "context"

type GenerationModelExecutionTrace struct {
	PrimaryModel         string `json:"primaryModel"`
	PrimaryUsedModel     string `json:"primaryUsedModel"`
	PrimaryFailed        bool   `json:"primaryFailed"`
	PrimaryFailureReason string `json:"primaryFailureReason"`

	// BackupModel is the configured backup list; BackupRequestedModel is the
	// entry from it that answered, and BackupUsedModel is the name the
	// gateway reported for that answer.
	BackupModel          string `json:"backupModel"`
	BackupUsed           bool   `json:"backupUsed"`
	BackupRequestedModel string `json:"backupRequestedModel"`
	BackupUsedModel      string `json:"backupUsedModel"`
	BackupSucceeded      bool   `json:"backupSucceeded"`
	BackupFailureReason  string `json:"backupFailureReason"`
}

type RecapExecutionTrace struct {
	Generation GenerationModelExecutionTrace `json:"generation"`
}

type ConditionalModelExecutionTrace struct {
	Generation    GenerationModelExecutionTrace `json:"generation"`
	Attempted     bool                          `json:"attempted"`
	Succeeded     bool                          `json:"succeeded"`
	FailureReason string                        `json:"failureReason"`
}

type CondensedExecutionTrace struct {
	Generation GenerationModelExecutionTrace  `json:"generation"`
	Check      ConditionalModelExecutionTrace `json:"check"`
}

type TranslationExecutionTrace struct {
	Generation GenerationModelExecutionTrace  `json:"generation"`
	Check      ConditionalModelExecutionTrace `json:"check"`
}

type recapExecutionTraceContextKey struct{}
type condensedExecutionTraceContextKey struct{}
type translationExecutionTraceContextKey struct{}

func WithRecapExecutionTrace(ctx context.Context, trace *RecapExecutionTrace) context.Context {
	return context.WithValue(ctx, recapExecutionTraceContextKey{}, trace)
}

func WithCondensedExecutionTrace(ctx context.Context, trace *CondensedExecutionTrace) context.Context {
	return context.WithValue(ctx, condensedExecutionTraceContextKey{}, trace)
}

func WithTranslationExecutionTrace(ctx context.Context, trace *TranslationExecutionTrace) context.Context {
	return context.WithValue(ctx, translationExecutionTraceContextKey{}, trace)
}

func recapExecutionTraceFromContext(ctx context.Context) *RecapExecutionTrace {
	trace, _ := ctx.Value(recapExecutionTraceContextKey{}).(*RecapExecutionTrace)
	return trace
}

func condensedExecutionTraceFromContext(ctx context.Context) *CondensedExecutionTrace {
	trace, _ := ctx.Value(condensedExecutionTraceContextKey{}).(*CondensedExecutionTrace)
	return trace
}

func translationExecutionTraceFromContext(ctx context.Context) *TranslationExecutionTrace {
	trace, _ := ctx.Value(translationExecutionTraceContextKey{}).(*TranslationExecutionTrace)
	return trace
}
