package s3test

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/xlsft/safe/config"
	"github.com/xlsft/safe/internal/transport/s3client"
	"io"
	"net/http"
	"strconv"
	"strings"
)

type httpFunc func(*http.Request) *http.Response

func (f httpFunc) Do(r *http.Request) (*http.Response, error) {
	res := f(r)
	res.Request = r
	return res, nil
}
func Response(status int, b string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Length": {strconv.Itoa(len(b))}}, ContentLength: int64(len(b)), Body: io.NopCloser(strings.NewReader(b))}
}
func New(f httpFunc) *s3client.Client {
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, HTTPClient: f, RetryMaxAttempts: 1}
	return &s3client.Client{Config: config.S3{Bucket: "fixture", Prefix: "p/"}, API: s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })}
}
