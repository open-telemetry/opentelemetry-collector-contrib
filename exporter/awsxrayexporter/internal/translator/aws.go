// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/translator"

import (
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"go.opentelemetry.io/collector/pdata/pcommon"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/metadata"
	awsxray "github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray"
)

func makeAws(attributes map[string]pcommon.Value, resource pcommon.Resource, logGroupNames []string) (map[string]pcommon.Value, *awsxray.AWSData) {
	var (
		cloud        string
		service      string
		account      string
		zone         string
		hostID       string
		hostType     string
		amiID        string
		container    string
		namespace    string
		deployID     string
		versionLabel string
		operation    string
		remoteRegion string
		requestID    string
		queueURL     string
		tableName    string
		tableNames   []string
		sdk          string
		sdkName      string
		sdkLanguage  string
		sdkVersion   string
		autoVersion  string
		containerID  string
		clusterName  string
		podUID       string
		clusterArn   string
		containerArn string
		taskArn      string
		taskFamily   string
		launchType   string
		logGroups    pcommon.Slice
		logGroupArns pcommon.Slice
		cwl          []awsxray.LogGroupMetadata
		ec2          *awsxray.EC2Metadata
		ecs          *awsxray.ECSMetadata
		ebs          *awsxray.BeanstalkMetadata
		eks          *awsxray.EKSMetadata
	)

	filtered := make(map[string]pcommon.Value)
	for key, value := range resource.Attributes().All() {
		switch key {
		case string(conventions.CloudProviderKey):
			cloud = value.Str()
		case string(conventions.CloudPlatformKey):
			service = value.Str()
		case string(conventions.CloudAccountIDKey):
			account = value.Str()
		case string(conventions.CloudAvailabilityZoneKey):
			zone = value.Str()
		case string(conventions.HostIDKey):
			hostID = value.Str()
		case string(conventions.HostTypeKey):
			hostType = value.Str()
		case string(conventions.HostImageIDKey):
			amiID = value.Str()
		case string(conventions.ContainerNameKey):
			if container == "" {
				container = value.Str()
			}
		case string(conventions.K8SPodNameKey):
			podUID = value.Str()
		case string(conventions.ServiceNamespaceKey):
			namespace = value.Str()
		case string(conventions.ServiceInstanceIDKey):
			deployID = value.Str()
		case string(conventions.ServiceVersionKey):
			versionLabel = value.Str()
		case string(conventions.TelemetrySDKNameKey):
			sdkName = value.Str()
		case string(conventions.TelemetrySDKLanguageKey):
			sdkLanguage = value.Str()
		case string(conventions.TelemetrySDKVersionKey):
			sdkVersion = value.Str()
		case "telemetry.auto.version", string(conventions.TelemetryDistroVersionKey):
			autoVersion = value.Str()
		case string(conventions.ContainerIDKey):
			containerID = value.Str()
		case string(conventions.K8SClusterNameKey):
			clusterName = value.Str()
		case string(conventions.AWSECSClusterARNKey):
			clusterArn = value.Str()
		case string(conventions.AWSECSContainerARNKey):
			containerArn = value.Str()
		case string(conventions.AWSECSTaskARNKey):
			taskArn = value.Str()
		case string(conventions.AWSECSTaskFamilyKey):
			taskFamily = value.Str()
		case string(conventions.AWSECSLaunchtypeKey):
			launchType = value.Str()
		case string(conventions.AWSLogGroupNamesKey):
			logGroups = normalizeToSlice(value)
		case string(conventions.AWSLogGroupARNsKey):
			logGroupArns = normalizeToSlice(value)
		}
	}

	if awsOperation, ok := attributes[awsxray.AWSOperationAttribute]; ok {
		operation = awsOperation.Str()
	} else if rpcMethod, ok := attributes[string(conventions.RPCMethodKey)]; ok {
		operation = rpcMethod.Str()
		if metadata.ExporterAwsxrayEmitV1RPCConventionsFeatureGate.IsEnabled() {
			// Migrated AWS SDK instrumentation emits Service/Operation in rpc.method.
			// X-Ray needs only the operation name.
			if system, ok := attributes[string(conventions.RPCSystemNameKey)]; ok && system.Str() == awsAPIRPCSystem {
				if _, method, ok := strings.Cut(operation, "/"); ok && method != "" {
					operation = method
				}
			}
		}
	}

	for key, value := range attributes {
		switch key {
		case string(conventions.RPCMethodKey):
			// Deterministically handled with if else above
		case awsxray.AWSOperationAttribute:
			// Deterministically handled with if else above
		case awsxray.AWSAccountAttribute:
			if value.Type() != pcommon.ValueTypeEmpty {
				account = value.Str()
			}
		case awsxray.AWSRegionAttribute:
			remoteRegion = value.Str()
		case awsxray.AWSRequestIDAttribute,
			awsxray.AWSRequestIDAttribute2:
			requestID = value.Str()
		case awsxray.AWSQueueURLAttribute,
			awsxray.AWSQueueURLAttribute2,
			string(conventions.AWSSQSQueueURLKey):
			queueURL = value.Str()
		case awsxray.AWSTableNameAttribute,
			awsxray.AWSTableNameAttribute2:
			tableName = value.Str()
		default:
			filtered[key] = value
		}
	}
	if cloud != conventions.CloudProviderAWS.Value.AsString() && cloud != "" {
		return filtered, nil // not AWS so return nil
	}

	// Favor Semantic Conventions for specific SQS and DynamoDB attributes.
	// TODO: Remove "messaging.url" fallback when exporter.awsxray.DontEmitV0HTTPNetworkConventions is removed.
	// Python's boto3sqs instrumentation still reports the queue URL only as messaging.url, so it stays
	// supported for SQS messaging spans even when DontEmitV0 is enabled.
	if !metadata.ExporterAwsxrayDontEmitV0HTTPNetworkConventionsFeatureGate.IsEnabled() || isSQSMessaging(attributes) {
		if value, ok := attributes["messaging.url"]; ok {
			queueURL = value.Str()
		}
	}
	// aws.sqs.queue.url is the current convention for the SQS queue URL; with EmitV1 it wins
	// over both messaging.url and the X-Ray specific aws.queue_url/aws.queue.url attributes.
	if metadata.ExporterAwsxrayEmitV1HTTPNetworkConventionsFeatureGate.IsEnabled() {
		if value, ok := attributes[string(conventions.AWSSQSQueueURLKey)]; ok {
			queueURL = value.Str()
		}
	}
	if value, ok := attributes[string(conventions.AWSDynamoDBTableNamesKey)]; ok {
		switch value.Type() {
		case pcommon.ValueTypeSlice:
			if value.Slice().Len() == 1 {
				tableName = value.Slice().At(0).Str()
			} else if value.Slice().Len() > 1 {
				tableName = ""
				tableNames = []string{}
				for i := 0; i < value.Slice().Len(); i++ {
					tableNames = append(tableNames, value.Slice().At(i).Str())
				}
			}
		case pcommon.ValueTypeStr:
			tableName = value.Str()
		}
	}

	// EC2 - add ec2 metadata to xray request if
	//       1. cloud.platfrom is set to "aws_ec2" or
	//       2. there is an non-blank host/instance id found
	if service == conventions.CloudPlatformAWSEC2.Value.AsString() || hostID != "" {
		ec2 = &awsxray.EC2Metadata{
			InstanceID:       awsxray.String(hostID),
			AvailabilityZone: awsxray.String(zone),
			InstanceSize:     awsxray.String(hostType),
			AmiID:            awsxray.String(amiID),
		}
	}

	// ECS
	if service == conventions.CloudPlatformAWSECS.Value.AsString() {
		ecs = &awsxray.ECSMetadata{
			ContainerName:    awsxray.String(container),
			ContainerID:      awsxray.String(containerID),
			AvailabilityZone: awsxray.String(zone),
			ContainerArn:     awsxray.String(containerArn),
			ClusterArn:       awsxray.String(clusterArn),
			TaskArn:          awsxray.String(taskArn),
			TaskFamily:       awsxray.String(taskFamily),
			LaunchType:       awsxray.String(launchType),
		}
	}

	// Beanstalk
	if service == conventions.CloudPlatformAWSElasticBeanstalk.Value.AsString() && deployID != "" {
		deployNum, err := strconv.ParseInt(deployID, 10, 64)
		if err != nil {
			deployNum = 0
		}
		ebs = &awsxray.BeanstalkMetadata{
			Environment:  awsxray.String(namespace),
			DeploymentID: aws.Int64(deployNum),
			VersionLabel: awsxray.String(versionLabel),
		}
	}

	// EKS or native Kubernetes
	if service == conventions.CloudPlatformAWSEKS.Value.AsString() || clusterName != "" {
		eks = &awsxray.EKSMetadata{
			ClusterName: awsxray.String(clusterName),
			Pod:         awsxray.String(podUID),
			ContainerID: awsxray.String(containerID),
		}
	}

	// Since we must couple log group ARNs and Log Group Names in the same CWLogs object, we first try to derive the
	// names from the ARN, then fall back to recording the names, if they do not exist in the resource
	// then pull from them from config.
	switch {
	case logGroupArns != (pcommon.Slice{}) && logGroupArns.Len() > 0:
		cwl = getLogGroupMetadata(logGroupArns, true)
	case logGroups != (pcommon.Slice{}) && logGroups.Len() > 0:
		cwl = getLogGroupMetadata(logGroups, false)
	case logGroupNames != nil:
		configSlice := pcommon.NewSlice()
		configSlice.EnsureCapacity(len(logGroupNames))

		for _, s := range logGroupNames {
			configSlice.AppendEmpty().SetStr(s)
		}

		cwl = getLogGroupMetadata(configSlice, false)
	}

	if sdkName != "" && sdkLanguage != "" {
		// Convention for SDK name for xray SDK information is e.g., `X-Ray SDK for Java`, `X-Ray for Go`.
		// We fill in with e.g, `opentelemetry for java` by using the conventions
		sdk = sdkName + " for " + sdkLanguage
	} else {
		sdk = sdkName
	}

	xray := &awsxray.XRayMetaData{
		SDK:                 awsxray.String(sdk),
		SDKVersion:          awsxray.String(sdkVersion),
		AutoInstrumentation: aws.Bool(autoVersion != ""),
	}

	awsData := &awsxray.AWSData{
		AccountID:    awsxray.String(account),
		Beanstalk:    ebs,
		CWLogs:       cwl,
		ECS:          ecs,
		EC2:          ec2,
		EKS:          eks,
		XRay:         xray,
		Operation:    awsxray.String(operation),
		RemoteRegion: awsxray.String(remoteRegion),
		RequestID:    awsxray.String(requestID),
		QueueURL:     awsxray.String(queueURL),
		TableName:    awsxray.String(tableName),
		TableNames:   tableNames,
	}
	return filtered, awsData
}

func getLogGroupNamesOrArns(logGroupNamesOrArns string) []string {
	// Split the input string by '&'
	items := strings.Split(logGroupNamesOrArns, "&")

	// Filter out empty strings
	var result []string
	for _, item := range items {
		if item != "" {
			result = append(result, item)
		}
	}

	return result
}

// Normalize value to slice.
// 1. String values are converted to a slice so that we can also handle resource
// attributes that are set using the OTEL_RESOURCE_ATTRIBUTES
// (multiple log group names or arns are separate by & like this "log-group1&log-group2&log-group3")
// 2. Slices are kept as they are
// 3. Other types will result in a empty slice so that we avoid panic.
func normalizeToSlice(v pcommon.Value) pcommon.Slice {
	switch v.Type() {
	case pcommon.ValueTypeStr:
		s := pcommon.NewSlice()
		logGroupNamesOrArns := getLogGroupNamesOrArns(v.Str())
		for _, logGroupOrArn := range logGroupNamesOrArns {
			s.AppendEmpty().SetStr(logGroupOrArn)
		}
		return s
	case pcommon.ValueTypeSlice:
		return v.Slice()
	default:
		return pcommon.NewSlice()
	}
}

// Given an array of log group ARNs, create a corresponding amount of LogGroupMetadata objects with log_group and arn
// populated, or given an array of just log group names, create the LogGroupMetadata objects with arn omitted
func getLogGroupMetadata(logGroups pcommon.Slice, isArn bool) []awsxray.LogGroupMetadata {
	var lgm []awsxray.LogGroupMetadata
	for i := 0; i < logGroups.Len(); i++ {
		if isArn {
			lgm = append(lgm, awsxray.LogGroupMetadata{
				Arn:      awsxray.String(logGroups.At(i).Str()),
				LogGroup: awsxray.String(parseLogGroup(logGroups.At(i).Str())),
			})
		} else {
			lgm = append(lgm, awsxray.LogGroupMetadata{
				LogGroup: awsxray.String(logGroups.At(i).Str()),
			})
		}
	}

	return lgm
}

// Log group name will always be in the 7th position of the ARN
// https://docs.aws.amazon.com/AmazonCloudWatch/latest/logs/iam-access-control-overview-cwl.html#CWL_ARN_Format
func parseLogGroup(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) >= 7 {
		return parts[6]
	}

	return arn
}

// messagingSystem is the attribute that semconv v1.45 renamed to messaging.system.name.
const messagingSystem = "messaging.system"

// isSQSMessaging reports whether the span describes Amazon SQS messaging.
// messaging.system.name takes precedence; messaging.system is still sent by instrumentation
// that predates semconv v1.45.
func isSQSMessaging(attributes map[string]pcommon.Value) bool {
	system, ok := attributes[string(conventions.MessagingSystemNameKey)]
	if !ok {
		system, ok = attributes[messagingSystem]
	}
	if !ok {
		return false
	}
	switch system.Str() {
	case conventions.MessagingSystemNameAWSSQS.Value.AsString(), "aws_sqs", "AmazonSQS":
		return true
	}
	return false
}
