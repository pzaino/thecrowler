package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jhillyerd/enmime/v2"
)

type legacyCauseError struct {
	message string
	cause   error
}

func (e legacyCauseError) Error() string { return e.message }
func (e legacyCauseError) Cause() error  { return e.cause }

func TestMailReadPartErrorPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		part *enmime.Part
		err  error
		want bool
	}{
		{
			name: "cleaner diagnostic on HTML",
			part: policyPart("text/html", "base64", ""),
			err:  base64CleanerDiagnostic('%'),
			want: true,
		},
		{
			name: "cleaner diagnostic on plain text",
			part: policyPart("text/plain", "base64", ""),
			err:  base64CleanerDiagnostic('*'),
			want: true,
		},
		{
			name: "cleaner diagnostic on binary attachment",
			part: policyPart("application/octet-stream", "base64", `attachment; filename="broken.bin"`),
			err:  base64CleanerDiagnostic('%'),
			want: true,
		},
		{
			name: "cleaner diagnostic on binary part without disposition",
			part: policyPart("application/octet-stream", "base64", ""),
			err:  base64CleanerDiagnostic('%'),
			want: true,
		},
		{
			name: "cleaner diagnostic on inline image",
			part: policyPart("image/png", "base64", `inline; filename="image.png"`),
			err:  base64CleanerDiagnostic('*'),
			want: true,
		},
		{
			name: "cleaner diagnostic with mixed-case transfer encoding",
			part: policyPart("application/pdf", " Base64 ", ""),
			err:  base64CleanerDiagnostic('%'),
			want: true,
		},
		{
			name: "cleaner diagnostic with escaped control byte",
			part: policyPart("application/octet-stream", "base64", ""),
			err:  base64CleanerDiagnostic(0),
			want: true,
		},
		{
			name: "cleaner diagnostic with escaped high byte",
			part: policyPart("application/octet-stream", "base64", ""),
			err:  base64CleanerDiagnostic(0xff),
			want: true,
		},
		{
			name: "cleaner diagnostic with escaped non-printable high byte",
			part: policyPart("application/octet-stream", "base64", ""),
			err:  base64CleanerDiagnostic(0x80),
			want: true,
		},
		{
			name: "cleaner diagnostic with escaped quote",
			part: policyPart("text/plain", "base64", ""),
			err:  base64CleanerDiagnostic('\''),
			want: true,
		},
		{
			name: "wrapped cleaner diagnostic",
			part: policyPart("text/plain", "base64", ""),
			err:  fmt.Errorf("decode content: %w", base64CleanerDiagnostic('%')),
			want: true,
		},
		{
			name: "cleaner diagnostic without transfer encoding",
			part: policyPart("text/plain", "", ""),
			err:  base64CleanerDiagnostic('%'),
			want: false,
		},
		{
			name: "cleaner diagnostic with non-base64 transfer encoding",
			part: policyPart("text/plain", "quoted-printable", ""),
			err:  base64CleanerDiagnostic('%'),
			want: false,
		},
		{
			name: "genuine corrupt input on plain text",
			part: policyPart("text/plain", "base64", ""),
			err:  base64.CorruptInputError(4),
			want: true,
		},
		{
			name: "genuine corrupt input on HTML",
			part: policyPart("text/html", "base64", ""),
			err:  base64.CorruptInputError(4),
			want: true,
		},
		{
			name: "genuine corrupt input on binary attachment",
			part: policyPart("application/octet-stream", "base64", `attachment; filename="broken.bin"`),
			err:  base64.CorruptInputError(4),
			want: false,
		},
		{
			name: "genuine corrupt input on other text subtype",
			part: policyPart("text/csv", "base64", ""),
			err:  base64.CorruptInputError(4),
			want: false,
		},
		{
			name: "standard wrapped genuine corrupt input remains outside built-in policy",
			part: policyPart("text/plain", "base64", ""),
			err:  fmt.Errorf("decode: %w", base64.CorruptInputError(4)),
			want: false,
		},
		{
			name: "legacy cause-wrapped genuine corrupt input on plain text",
			part: policyPart("text/plain", "base64", ""),
			err:  legacyCauseError{message: "decode: corrupt input", cause: base64.CorruptInputError(4)},
			want: true,
		},
		{
			name: "legacy cause-wrapped genuine corrupt input on HTML",
			part: policyPart("text/html", "base64", ""),
			err:  legacyCauseError{message: "decode: corrupt input", cause: base64.CorruptInputError(4)},
			want: true,
		},
		{
			name: "nested legacy cause-wrapped genuine corrupt input on plain text",
			part: policyPart("text/plain", "base64", ""),
			err: legacyCauseError{
				message: "outer",
				cause:   legacyCauseError{message: "inner", cause: base64.CorruptInputError(4)},
			},
			want: true,
		},
		{
			name: "legacy cause-wrapped genuine corrupt input on binary attachment",
			part: policyPart("application/octet-stream", "base64", `attachment; filename="broken.bin"`),
			err:  legacyCauseError{message: "decode: corrupt input", cause: base64.CorruptInputError(4)},
			want: false,
		},
		{
			name: "legacy cause-wrapped genuine corrupt input on other text subtype",
			part: policyPart("text/csv", "base64", ""),
			err:  legacyCauseError{message: "decode: corrupt input", cause: base64.CorruptInputError(4)},
			want: false,
		},
		{
			name: "legacy cause-wrapped unrelated error on base64 text part",
			part: policyPart("text/plain", "base64", ""),
			err:  legacyCauseError{message: "decode failed", cause: errors.New("disk read failed")},
			want: false,
		},
		{
			name: "unrelated error on base64 text part",
			part: policyPart("text/html", "base64", ""),
			err:  errors.New("unexpected end of input"),
			want: false,
		},
		{
			name: "EOF",
			part: policyPart("text/plain", "base64", ""),
			err:  io.EOF,
			want: false,
		},
		{
			name: "unexpected EOF",
			part: policyPart("text/plain", "base64", ""),
			err:  io.ErrUnexpectedEOF,
			want: false,
		},
		{
			name: "wrapped unexpected EOF",
			part: policyPart("text/plain", "base64", ""),
			err:  fmt.Errorf("read part: %w", io.ErrUnexpectedEOF),
			want: false,
		},
		{
			name: "simulated I/O failure",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("disk read failed"),
			want: false,
		},
		{
			name: "wrapped cancellation",
			part: policyPart("text/plain", "base64", ""),
			err:  fmt.Errorf("read part: %w", context.Canceled),
			want: false,
		},
		{
			name: "wrapped deadline",
			part: policyPart("text/plain", "base64", ""),
			err:  fmt.Errorf("read part: %w", context.DeadlineExceeded),
			want: false,
		},
		{
			name: "nil error",
			part: policyPart("text/plain", "base64", ""),
			err:  nil,
			want: false,
		},
		{
			name: "nil part",
			part: nil,
			err:  base64CleanerDiagnostic('%'),
			want: false,
		},
		{
			name: "nil part and error",
			part: nil,
			err:  nil,
			want: false,
		},
		{
			name: "superficially similar missing suffix",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected '%' in base64"),
			want: false,
		},
		{
			name: "superficially similar extra text",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected '%' in base64 stream extra"),
			want: false,
		},
		{
			name: "superficially similar double-quoted byte",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New(`unexpected "%" in base64 stream`),
			want: false,
		},
		{
			name: "superficially similar empty byte literal",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected '' in base64 stream"),
			want: false,
		},
		{
			name: "superficially similar overlapping prefix and suffix",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected in base64 stream"),
			want: false,
		},
		{
			name: "superficially similar absent byte literal",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected  in base64 stream"),
			want: false,
		},
		{
			name: "superficially similar multi-rune literal",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected 'ab' in base64 stream"),
			want: false,
		},
		{
			name: "superficially similar arbitrary wrapper text",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("decode content: unexpected '%' in base64 stream"),
			want: false,
		},
		{
			name: "superficially similar noncanonical escape",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New(`unexpected '\U00000025' in base64 stream`),
			want: false,
		},
		{
			name: "cleaner diagnostic for rune outside byte range",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected '😀' in base64 stream"),
			want: false,
		},
		{
			name: "cleaner diagnostic with trailing newline",
			part: policyPart("text/plain", "base64", ""),
			err:  errors.New("unexpected '%' in base64 stream\n"),
			want: false,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := mailReadPartErrorPolicy(test.part, test.err); got != test.want {
				t.Fatalf("mailReadPartErrorPolicy() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestParserRecoversSinglePartBase64(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		contentType    string
		disposition    string
		content        []byte
		wantText       string
		wantHTML       string
		wantAttachment bool
	}{
		{
			name:        "plain text",
			contentType: "text/plain; charset=utf-8",
			content:     []byte("Hello"),
			wantText:    "Hello",
		},
		{
			name:        "HTML",
			contentType: "text/html; charset=utf-8",
			content:     []byte("<p>Hello</p>"),
			wantHTML:    "<p>Hello</p>",
		},
		{
			name:           "binary attachment",
			contentType:    "application/octet-stream; name=\"data.bin\"",
			disposition:    `attachment; filename="data.bin"`,
			content:        []byte{0, 1, 2, 'H', 'i'},
			wantAttachment: true,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			raw := "From: sender@example.test\r\n" +
				"MIME-Version: 1.0\r\n" +
				"Content-Type: " + test.contentType + "\r\n"
			if test.disposition != "" {
				raw += "Content-Disposition: " + test.disposition + "\r\n"
			}
			raw += "Content-Transfer-Encoding: base64\r\n\r\n" +
				malformedBase64(test.content) + "\r\n"

			parsed, err := NewParser().Parse(context.Background(), RawMessage{
				RFC822: io.NopCloser(strings.NewReader(raw)),
			})
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if parsed.TextBody != test.wantText || parsed.HTMLBody != test.wantHTML {
				t.Errorf("bodies = (%q, %q), want (%q, %q)", parsed.TextBody, parsed.HTMLBody, test.wantText, test.wantHTML)
			}
			if !hasParserWarningCode(parsed.Warnings, "malformed_base64") {
				t.Fatalf("Warnings = %#v, want malformed_base64", parsed.Warnings)
			}
			if !test.wantAttachment {
				if len(parsed.Attachments) != 0 {
					t.Fatalf("Attachments = %#v, want none", parsed.Attachments)
				}
				return
			}

			if len(parsed.Attachments) != 1 {
				t.Fatalf("Attachments = %#v, want one", parsed.Attachments)
			}
			attachment := parsed.Attachments[0]
			defer closeAttachments(t, parsed.Attachments)
			if attachment.PartID == "" || attachment.Filename != "data.bin" ||
				attachment.Size != int64(len(test.content)) || attachment.SHA256 != sha256Hex(test.content) ||
				attachment.Truncated {
				t.Errorf("attachment = %#v", attachment)
			}
			content, err := io.ReadAll(attachment.Content)
			if err != nil {
				t.Fatalf("read attachment: %v", err)
			}
			if !bytes.Equal(content, test.content) {
				t.Errorf("attachment content = %v, want %v", content, test.content)
			}
			if !hasParserWarningForPart(parsed.Warnings, "malformed_base64", attachment.PartID) {
				t.Errorf("Warnings = %#v, want malformed_base64 on attachment part %q", parsed.Warnings, attachment.PartID)
			}
		})
	}
}

func TestParserRetainsGenuineBase64CorruptionAsEmptyContent(t *testing.T) {
	t.Parallel()

	// Enmime's base64CorruptInputCheck is a separate path from Base64Cleaner
	// recovery: it retains the part with nil content and a malformed_base64
	// error. Keep that established behaviour instead of reconstructing bytes or
	// forcing the part to be skipped.
	raw := "From: sender@example.test\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		"--m\r\n" +
		"Content-Type: application/octet-stream; name=\"bad.bin\"\r\n" +
		"Content-Disposition: attachment; filename=\"bad.bin\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"A\r\n" +
		"--m--\r\n"

	parsed, err := NewParser().Parse(context.Background(), RawMessage{
		RFC822: io.NopCloser(strings.NewReader(raw)),
	})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	defer closeAttachments(t, parsed.Attachments)

	if parsed.TextBody != "body" {
		t.Errorf("TextBody = %q, want %q", parsed.TextBody, "body")
	}
	if len(parsed.Attachments) != 1 {
		t.Fatalf("Attachments = %#v, want the retained corrupt part", parsed.Attachments)
	}
	attachment := parsed.Attachments[0]
	if attachment.Size != 0 || attachment.SHA256 != sha256Hex(nil) || attachment.Truncated {
		t.Errorf("attachment = %#v, want empty decoded content metadata", attachment)
	}
	content, err := io.ReadAll(attachment.Content)
	if err != nil {
		t.Fatalf("read attachment: %v", err)
	}
	if len(content) != 0 {
		t.Errorf("attachment content = %v, want empty", content)
	}
	if !hasParserWarningForPart(parsed.Warnings, "malformed_base64", attachment.PartID) {
		t.Errorf("Warnings = %#v, want malformed_base64 on %q", parsed.Warnings, attachment.PartID)
	}
	for _, warning := range parsed.Warnings {
		if warning.Code == "malformed_child_part" {
			t.Errorf("Warnings = %#v, genuine decoder corruption was incorrectly turned into a child skip", parsed.Warnings)
		}
	}
}

func TestParserRecoversFoldedBase64WithoutWarnings(t *testing.T) {
	t.Parallel()

	raw := "From: sender@example.test\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"SGVs\r\nbG8=\r\n" +
		"--m\r\n" +
		"Content-Type: application/octet-stream; name=\"data.bin\"\r\n" +
		"Content-Disposition: attachment; filename=\"data.bin\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"AAEC\r\nAwQ=\r\n" +
		"--m--\r\n"

	parsed, err := NewParser().Parse(context.Background(), RawMessage{
		RFC822: io.NopCloser(strings.NewReader(raw)),
	})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	defer closeAttachments(t, parsed.Attachments)

	if parsed.TextBody != "Hello" {
		t.Errorf("TextBody = %q, want %q", parsed.TextBody, "Hello")
	}
	if len(parsed.Attachments) != 1 {
		t.Fatalf("Attachments = %#v, want one", parsed.Attachments)
	}
	content, err := io.ReadAll(parsed.Attachments[0].Content)
	if err != nil {
		t.Fatalf("read attachment: %v", err)
	}
	if !bytes.Equal(content, []byte{0, 1, 2, 3, 4}) {
		t.Errorf("attachment content = %v, want %v", content, []byte{0, 1, 2, 3, 4})
	}
	if hasParserWarningCode(parsed.Warnings, "malformed_base64") {
		t.Errorf("Warnings = %#v, valid folded base64 produced a malformed_base64 warning", parsed.Warnings)
	}
}

func TestParserRetainsBase64SiblingsInOrder(t *testing.T) {
	t.Parallel()

	raw := "From: sender@example.test\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
		"Before body.\r\n" +
		base64AttachmentPart("before.bin", []byte("Before"), false) +
		base64AttachmentPart("middle.bin", []byte("Middle"), true) +
		"--m\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" +
		"<p>After body.</p>\r\n" +
		base64AttachmentPart("after.bin", []byte("After"), false) +
		"--m--\r\n"

	parsed, err := NewParser().Parse(context.Background(), RawMessage{
		RFC822: io.NopCloser(strings.NewReader(raw)),
	})
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	defer closeAttachments(t, parsed.Attachments)

	if parsed.TextBody != "Before body." || parsed.HTMLBody != "<p>After body.</p>" {
		t.Errorf("bodies = (%q, %q), want siblings before and after the malformed part", parsed.TextBody, parsed.HTMLBody)
	}
	if len(parsed.Attachments) != 3 {
		t.Fatalf("Attachments = %#v, want three in order", parsed.Attachments)
	}
	wantNames := []string{"before.bin", "middle.bin", "after.bin"}
	wantContent := [][]byte{[]byte("Before"), []byte("Middle"), []byte("After")}
	for index, attachment := range parsed.Attachments {
		content, err := io.ReadAll(attachment.Content)
		if err != nil {
			t.Fatalf("read Attachments[%d]: %v", index, err)
		}
		if attachment.Filename != wantNames[index] || !bytes.Equal(content, wantContent[index]) {
			t.Errorf("Attachments[%d] = (%q, %q), want (%q, %q)", index, attachment.Filename, content, wantNames[index], wantContent[index])
		}
	}
	if !hasParserWarningForPart(parsed.Warnings, "malformed_base64", parsed.Attachments[1].PartID) {
		t.Errorf("Warnings = %#v, want malformed_base64 on middle part %q", parsed.Warnings, parsed.Attachments[1].PartID)
	}
}

func TestParserRecoveredAttachmentHonorsRetentionAndPolicy(t *testing.T) {
	t.Parallel()

	raw := "From: sender@example.test\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
		"--m\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		base64AttachmentPart("broken.bin", []byte("Hello"), true) +
		"--m--\r\n"

	t.Run("retention limit keeps metadata without content or hash", func(t *testing.T) {
		t.Parallel()

		parsed, err := NewParser(WithMaxPartBytes(4)).Parse(context.Background(), RawMessage{
			RFC822: io.NopCloser(strings.NewReader(raw)),
		})
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if len(parsed.Attachments) != 1 {
			t.Fatalf("Attachments = %#v, want one metadata-only attachment", parsed.Attachments)
		}
		attachment := parsed.Attachments[0]
		if !attachment.Truncated || attachment.Content != nil || attachment.Size != 5 || attachment.SHA256 != "" {
			t.Errorf("attachment = %#v, want truncated metadata with no retained bytes or hash", attachment)
		}
		if !hasParserWarningForPart(parsed.Warnings, "part_too_large", attachment.PartID) ||
			!hasParserWarningForPart(parsed.Warnings, "malformed_base64", attachment.PartID) {
			t.Errorf("Warnings = %#v, want retention and malformed warnings on %q", parsed.Warnings, attachment.PartID)
		}
	})

	tests := []struct {
		name     string
		policy   AttachmentPolicy
		limits   Limits
		wantCode string
	}{
		{
			name:     "blocked media type",
			policy:   AttachmentPolicy{Include: true, BlockedMediaTypes: []string{"application/octet-stream"}},
			limits:   Limits{MaxAttachmentBytes: 100, MaxTotalAttachmentBytes: 100, MaxAttachments: 10},
			wantCode: attachmentSkipBlocked,
		},
		{
			name:     "per-attachment size limit",
			policy:   AttachmentPolicy{Include: true},
			limits:   Limits{MaxAttachmentBytes: 4, MaxTotalAttachmentBytes: 100, MaxAttachments: 10},
			wantCode: attachmentSkipTooLarge,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			parsed, err := NewParser(WithAttachmentPolicy(test.policy, test.limits)).Parse(context.Background(), RawMessage{
				RFC822: io.NopCloser(strings.NewReader(raw)),
			})
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if len(parsed.Attachments) != 0 {
				t.Fatalf("Attachments = %#v, recovered attachment bypassed %s", parsed.Attachments, test.name)
			}
			if !hasParserWarningCode(parsed.Warnings, test.wantCode) {
				t.Errorf("Warnings = %#v, want %q", parsed.Warnings, test.wantCode)
			}
		})
	}
}

func TestParserMaxMIMEPartsRemainsFatal(t *testing.T) {
	t.Parallel()

	message := multipartAttachmentMessage(
		attachmentPart("one.txt", "text/plain", "one"),
		attachmentPart("two.txt", "text/plain", "two"),
	)
	parser := &mimeParser{
		parser: enmime.NewParser(
			enmime.SkipMalformedParts(true),
			enmime.SetReadPartErrorPolicy(mailReadPartErrorPolicy),
			enmime.MaxMIMEParts(2),
		),
		maxPartBytes:            defaultMaxPartBytes,
		maxEmbeddedMessageDepth: DefaultSourceConfig().Crawl.Limits.MaxEmbeddedMessageDepth,
	}

	_, err := parser.Parse(context.Background(), RawMessage{
		RFC822: io.NopCloser(strings.NewReader(message)),
	})
	if err == nil {
		t.Fatal("Parse() error = nil, want TooManyPartsError")
	}
	var limitErr *enmime.TooManyPartsError
	if !errors.As(err, &limitErr) {
		t.Fatalf("Parse() error = %v, want TooManyPartsError", err)
	}
	if limitErr.Limit != 2 {
		t.Errorf("TooManyPartsError.Limit = %d, want 2", limitErr.Limit)
	}
	var mailErr *Error
	if !errors.As(err, &mailErr) || mailErr.Kind != ErrorMalformed {
		t.Fatalf("Parse() error = %#v, want ErrorMalformed wrapper", err)
	}
}

func TestParserPropagatesCancellationAndRootReadErrors(t *testing.T) {
	t.Parallel()

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := NewParser().Parse(ctx, RawMessage{
			RFC822: io.NopCloser(strings.NewReader("Content-Type: text/plain\r\n\r\nbody")),
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Parse() error = %v, want context.Canceled", err)
		}
	})

	t.Run("nonrecoverable reader error", func(t *testing.T) {
		t.Parallel()

		_, err := NewParser().Parse(context.Background(), RawMessage{
			RFC822: io.NopCloser(errorReader{err: errors.New("simulated transport failure")}),
		})
		if err == nil {
			t.Fatal("Parse() error = nil, want a malformed-message error")
		}
		var mailErr *Error
		if !errors.As(err, &mailErr) || mailErr.Kind != ErrorMalformed {
			t.Fatalf("Parse() error = %#v, want ErrorMalformed", err)
		}
	})
}

func policyPart(contentType, transferEncoding, disposition string) *enmime.Part {
	part := enmime.NewPart(contentType)
	if transferEncoding != "" {
		part.Header.Set("Content-Transfer-Encoding", transferEncoding)
	}
	if disposition != "" {
		part.Header.Set("Content-Disposition", disposition)
	}
	return part
}

func base64CleanerDiagnostic(value byte) error {
	return fmt.Errorf("unexpected %q in base64 stream", value)
}

func malformedBase64(content []byte) string {
	encoded := base64.StdEncoding.EncodeToString(content)
	return encoded[:2] + "*" + encoded[2:] + "%%%"
}

func base64AttachmentPart(filename string, content []byte, malformed bool) string {
	encoded := base64.StdEncoding.EncodeToString(content)
	if malformed {
		encoded = encoded[:2] + "*" + encoded[2:] + "%%%"
	}
	return "--m\r\n" +
		"Content-Type: application/octet-stream; name=\"" + filename + "\"\r\n" +
		"Content-Disposition: attachment; filename=\"" + filename + "\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		encoded + "\r\n"
}

func hasParserWarningCode(warnings []ParserWarning, code string) bool {
	for _, warning := range warnings {
		if warning.Code == code {
			return true
		}
	}
	return false
}

func hasParserWarningForPart(warnings []ParserWarning, code, partID string) bool {
	for _, warning := range warnings {
		if warning.Code == code && warning.PartID == partID {
			return true
		}
	}
	return false
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}
