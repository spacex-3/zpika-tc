package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type r2Store struct {
	client    *s3.Client
	bucket    string
	publicURL string
}

func newR2Store(ctx context.Context, appConfig appConfig) (*r2Store, error) {
	awsConfig, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("auto"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(appConfig.R2AccessKeyID, appConfig.R2SecretAccessKey, "")),
	)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(awsConfig, func(options *s3.Options) {
		options.BaseEndpoint = aws.String(appConfig.R2Endpoint)
		options.UsePathStyle = true
		options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	return &r2Store{client: client, bucket: appConfig.R2Bucket, publicURL: appConfig.R2PublicURL}, nil
}

func (s *r2Store) Put(ctx context.Context, key, contentType string, size int64, body io.Reader, expiresAt time.Time) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), Body: body,
		ContentLength: aws.Int64(size), ContentType: aws.String(contentType),
		CacheControl: aws.String("no-store"),
		Metadata:     map[string]string{"expires-at": strconv.FormatInt(expiresAt.Unix(), 10)},
	}, func(o *s3.Options) {
		// An HTTP upload cannot rewind for signing or retries.
		o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
		o.RetryMaxAttempts = 1
	})
	return err
}

var uploadKey = regexp.MustCompile(`^tc/v1/[0-9]{10}/[A-Za-z0-9_-]{24}\.[a-z0-9]{2,5}$`)

func (s *r2Store) Delete(ctx context.Context, key string) error {
	if !uploadKey.MatchString(key) {
		return fmt.Errorf("refusing to delete key outside tc prefix")
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	return err
}

func (s *r2Store) DeleteExpired(ctx context.Context, now time.Time) (int, error) {
	deleted := 0
	var continuation *string
	for {
		output, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(s.bucket), Prefix: aws.String("tc/v1/"), ContinuationToken: continuation,
		})
		if err != nil {
			return deleted, err
		}
		for _, object := range output.Contents {
			if object.Key == nil || !uploadKey.MatchString(*object.Key) {
				continue
			}
			remainder := strings.TrimPrefix(*object.Key, "tc/v1/")
			expiryText, _, found := strings.Cut(remainder, "/")
			expiry, err := strconv.ParseInt(expiryText, 10, 64)
			if !found || err != nil || now.Unix() < expiry {
				continue
			}
			if err := s.Delete(ctx, *object.Key); err != nil {
				return deleted, err
			}
			deleted++
		}
		if output.IsTruncated == nil || !*output.IsTruncated || output.NextContinuationToken == nil {
			return deleted, nil
		}
		continuation = output.NextContinuationToken
	}
}

func (s *r2Store) PublicURL(key string) string {
	parts := strings.Split(key, "/")
	for index := range parts {
		parts[index] = url.PathEscape(parts[index])
	}
	return s.publicURL + "/" + strings.Join(parts, "/")
}
