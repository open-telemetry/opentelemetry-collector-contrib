// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
package ec2

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	testIP         = "ip-12-34-56-78.us-west-2.compute.internal"
	testDomu       = "domu-12-34-56-78.us-west-2.compute.internal"
	testEC2        = "ec2amaz-12-34-56-78.us-west-2.compute.internal"
	customHost     = "custom-hostname"
	testInstanceID = "i-0123456789"
)

func TestDefaultHostname(t *testing.T) {
	assert.True(t, isDefaultHostname(testIP))
	assert.True(t, isDefaultHostname(testDomu))
	assert.True(t, isDefaultHostname(testEC2))
	assert.False(t, isDefaultHostname(customHost))
}

func TestGetHostname(t *testing.T) {
	logger := zap.NewNop()

	hostInfo := &HostInfo{
		InstanceID:  testInstanceID,
		EC2Hostname: testIP,
	}
	assert.Equal(t, testInstanceID, hostInfo.GetHostname(logger))

	hostInfo = &HostInfo{
		InstanceID:  testInstanceID,
		EC2Hostname: customHost,
	}
	assert.Equal(t, customHost, hostInfo.GetHostname(logger))
}

func TestGetHostInfo(t *testing.T) {
	tests := []struct {
		name         string
		hostname     string
		wantHostname string
		wantWarnings int
	}{
		{name: "custom hostname", hostname: customHost, wantHostname: customHost},
		{name: "at size limit", hostname: strings.Repeat("a", maxHostnameSize), wantHostname: strings.Repeat("a", maxHostnameSize)},
		{name: "over size limit", hostname: strings.Repeat("a", maxHostnameSize+1), wantWarnings: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			responses := map[string]string{
				"/latest/api/token":                          "token",
				"/latest/meta-data/instance-id":              testInstanceID,
				"/latest/dynamic/instance-identity/document": `{"instanceId":"` + testInstanceID + `"}`,
				"/latest/meta-data/hostname":                 tt.hostname,
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
				_, err := w.Write([]byte(responses[r.URL.Path]))
				assert.NoError(t, err)
			}))
			defer server.Close()
			t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", server.URL)
			t.Setenv("AWS_EC2_METADATA_DISABLED", "false")

			core, logs := observer.New(zap.WarnLevel)
			hostInfo := GetHostInfo(t.Context(), zap.New(core))
			assert.Equal(t, testInstanceID, hostInfo.InstanceID)
			assert.Equal(t, tt.wantHostname, hostInfo.EC2Hostname)
			assert.Equal(t, tt.wantWarnings, logs.FilterMessage("Failed to read EC2 hostname content").Len())
			assert.Equal(t, tt.wantWarnings, logs.Len())
		})
	}
}

func TestClusterNameFromEC2Tags(t *testing.T) {
	tests := []struct {
		name        string
		ec2Tags     *ec2.DescribeTagsOutput
		clusterName string
		err         string
	}{
		{
			name: "missing cluster name tag",
			ec2Tags: &ec2.DescribeTagsOutput{
				NextToken: new("NextToken"),
				Tags: []types.TagDescription{
					{Key: new("some key"), Value: new("some value")},
				},
			},
			err: "no tag found with prefix \"kubernetes.io/cluster/\"",
		},
		{
			name: "cluster name tag only has the prefix",
			ec2Tags: &ec2.DescribeTagsOutput{
				NextToken: new("NextToken"),
				Tags: []types.TagDescription{
					{Key: new("some key"), Value: new("some value")},
					{Key: new("kubernetes.io/cluster/"), Value: new("some value")},
				},
			},
			err: "missing cluster name in \"kubernetes.io/cluster/\" tag",
		},
		{
			name: "cluster name is available",
			ec2Tags: &ec2.DescribeTagsOutput{
				NextToken: new("NextToken"),
				Tags: []types.TagDescription{
					{Key: new("some key"), Value: new("some value")},
					{Key: new("kubernetes.io/cluster/myclustername"), Value: new("some value")},
				},
			},
			clusterName: "myclustername",
		},
	}

	for _, testInstance := range tests {
		t.Run(testInstance.name, func(t *testing.T) {
			clusterName, err := clusterNameFromTags(testInstance.ec2Tags)
			if err != nil || testInstance.err != "" {
				assert.EqualError(t, err, testInstance.err)
			} else {
				assert.Equal(t, testInstance.clusterName, clusterName)
			}
		})
	}
}
