package logging

import (
	"testing"
)

const benchShort = "connect postgres://admin:dbpass@db.internal:5432/app"

const benchRealistic = `webhook delivery failed event_id=evt_001 organization_id=org_42 ` +
	`url=https://api.example.com/hooks/accordrail?X-Amz-Signature=9f8e7d6c5b4a3210&X-Amz-Expires=900 ` +
	`Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20260102/us-east-1/s3/aws4_request, ` +
	`SignedHeaders=host;x-amz-date, Signature=9f8e7d6c5b4a32109f8e7d6c5b4a3210 ` +
	`retry with Bearer "abc.def.ghi" after 250ms, attempt 2 of 5, last error: context deadline exceeded`

func BenchmarkSanitizeShort(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = Sanitize(benchShort, 0)
	}
}

func BenchmarkSanitizeRealistic(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = Sanitize(benchRealistic, 0)
	}
}
