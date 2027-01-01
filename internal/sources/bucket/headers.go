package bucket

import (
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// The SDK exposes only the first value of repeated GET fields. Combine
// list fields and user metadata in wire order, leaving embedded commas intact.
func objectHeaders(o *s3.GetObjectOutput) (map[string]string, map[string]string, error) {
	res, ok := middleware.GetRawResponse(o.ResultMetadata).(*smithyhttp.Response)
	if !ok || res == nil || res.Response == nil {
		return nil, nil, errors.New("missing S3 GetObject response headers")
	}
	headers := make(map[string]string)
	for key, name := range map[string]string{
		"type": "Content-Type", "disposition": "Content-Disposition",
		"encoding": "Content-Encoding", "language": "Content-Language",
		"cache": "Cache-Control", "expires": "Expires",
		"redirect": "X-Amz-Website-Redirect-Location",
	} {
		values := res.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		if len(values) > 1 && key != "cache" && key != "language" && key != "encoding" {
			return nil, nil, fmt.Errorf("repeated S3 %s header", name)
		}
		headers[key] = strings.Join(values, ", ")
	}
	metadata := make(map[string]string)
	for name, values := range res.Header {
		if key, ok := strings.CutPrefix(strings.ToLower(name), "x-amz-meta-"); ok {
			metadata[key] = strings.Join(values, ", ")
		}
	}
	return headers, metadata, nil
}
