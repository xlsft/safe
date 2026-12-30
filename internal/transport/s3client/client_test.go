package s3client

import (
	"github.com/xlsft/safe/config"
	"io"
	"os"
	"testing"
)

func TestS3Configuration(t *testing.T) {
	for _, k := range []string{"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(k, "")
	}
	f := t.TempDir() + "/config"
	t.Setenv("AWS_CONFIG_FILE", f)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", f+".none")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	cfg := config.S3{Profile: "safe", Credentials: config.Secret{Key: "source"}}
	raw := []byte(`{"access_key_id":"example","secret_access_key":"testing","session_token":"temporary"}`)
	var err error
	resolve := func(config.Secret) ([]byte, error) { return raw, err }
	open := func() (*Client, error) { return New(WithRetries(t.Context(), 0), cfg, resolve) }
	bad := func() {
		t.Helper()
		if _, e := open(); e == nil {
			t.Error("accepted invalid profile")
		}
	}
	bad()
	if e := os.WriteFile(f, []byte("[profile safe]\noutput=json\n"), 0600); e != nil {
		t.Fatal(e)
	}
	bad()
	if e := os.WriteFile(f, []byte("[profile safe]\nregion=us-east-1\n"), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := open()
	if e != nil {
		t.Fatal(e)
	}
	v, e := c.API.Options().Credentials.Retrieve(t.Context())
	if e != nil || v.SessionToken != "temporary" {
		t.Fatal("credential resolution")
	}
	raw = []byte("{}")
	bad()
	err = io.ErrUnexpectedEOF
	bad()
}
