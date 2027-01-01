package bucket

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/xlsft/safe/internal/transport/s3client"
)

// Probe tests the same prefix-scoped list permission as Capture, even for
// empty sources. It never walks additional pages or fetches object contents.
func Probe(ctx context.Context, c *s3client.Client) error {
	_, err := c.API.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: &c.Config.Bucket, Prefix: c.Key(""), MaxKeys: aws.Int32(1),
		EncodingType: types.EncodingTypeUrl,
	})
	return err
}
