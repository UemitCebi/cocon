// Package s3test starts an S3-compatible server (Versity S3 Gateway on a
// POSIX directory) for tests of S3 code. MinIO no longer publishes images.
package s3test

import (
	"context"
	"net/http"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"cocon.xebi.io/internal/s3"
)

// Image is the S3 server the tests run against. It checks SigV4 signatures
// like AWS.
const Image = "versity/versitygw:v1.12.0"

// Start runs the server until the test ends, creates the buckets and returns the
// account's config (path-style endpoint on 127.0.0.1).
func Start(t *testing.T, buckets ...string) s3.Config {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image: Image,
			Entrypoint: []string{"/bin/sh", "-c", "mkdir -p /tmp/s3/data /tmp/s3/meta && exec /usr/local/bin/versitygw " +
				"--access cocon-test --secret cocon-test-secret posix --sidecar /tmp/s3/meta /tmp/s3/data"},
			ExposedPorts: []string{"7070/tcp"},
			WaitingFor:   wait.ForListeningPort("7070/tcp"),
		}})
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := ctr.PortEndpoint(ctx, "7070/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	cfg := s3.Config{AccessKeyID: "cocon-test", SecretAccessKey: "cocon-test-secret", Region: "us-east-1", Endpoint: ep}
	c, err := s3.New(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range buckets {
		if err := c.CreateBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}
