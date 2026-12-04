// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/receiver/receivertest"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	stats "k8s.io/kubelet/pkg/apis/stats/v1alpha1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

// TestMetadataErrorCases walks through the error cases of collecting
// metadata. Happy paths are covered in metadata_test.go and volume_test.go.
func TestMetadataErrorCases(t *testing.T) {
	tests := []struct {
		name                            string
		metricGroupsToCollect           map[MetricGroup]bool
		testScenario                    func(acc *metricDataAccumulator)
		metadata                        Metadata
		numMDs                          int
		droppedPoints                   int
		errMessages                     []string
		detailedPVCLabelsSetterOverride func(rb *metadata.ResourceBuilder, volCacheID, volumeClaim, namespace string) error
	}{
		{
			name: "Fails to get container metadata",
			metricGroupsToCollect: map[MetricGroup]bool{
				ContainerMetricGroup: true,
			},
			metadata: NewMetadata([]MetadataLabel{MetadataLabelContainerID}, &v1.PodList{
				Items: []v1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{
							UID: "pod-uid-123",
						},
						Spec: v1.PodSpec{
							Containers: []v1.Container{
								{
									Name: "container2",
								},
							},
						},
					},
				},
			}, NodeInfo{}, nil),
			testScenario: func(acc *metricDataAccumulator) {
				now := metav1.Now()
				podStats := &stats.PodStats{
					PodRef: stats.PodReference{
						UID: "pod-uid-123",
					},
				}
				containerStats := &stats.ContainerStats{
					Name:      "container1",
					StartTime: now,
					Memory: &stats.MemoryStats{
						UsageBytes:      uint64Ptr(100),
						WorkingSetBytes: uint64Ptr(50),
					},
				}

				acc.containerStats(podStats, containerStats)
			},
			numMDs:        0,
			droppedPoints: 2,
			errMessages: []string{
				`failed to fetch metadata for container "container1" in pod ""`,
			},
		},
		{
			name: "Fails to get volume metadata - no pods data",
			metricGroupsToCollect: map[MetricGroup]bool{
				VolumeMetricGroup: true,
			},
			metadata: NewMetadata([]MetadataLabel{MetadataLabelVolumeType}, nil, NodeInfo{}, nil),
			testScenario: func(acc *metricDataAccumulator) {
				podStats := &stats.PodStats{
					PodRef: stats.PodReference{
						UID: "pod-uid-123",
					},
				}
				volumeStats := &stats.VolumeStats{
					Name: "volume-1",
					FsStats: stats.FsStats{
						AvailableBytes: uint64Ptr(10),
						CapacityBytes:  uint64Ptr(20),
					},
				}

				acc.volumeStats(podStats, volumeStats)
			},
			numMDs:        0,
			droppedPoints: 2,
			errMessages: []string{
				`failed to fetch metadata for volume "volume-1" in pod ""`,
			},
		},
		{
			name: "Fails to get volume metadata - volume not found",
			metricGroupsToCollect: map[MetricGroup]bool{
				VolumeMetricGroup: true,
			},
			metadata: NewMetadata([]MetadataLabel{MetadataLabelVolumeType}, &v1.PodList{
				Items: []v1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{
							UID: "pod-uid-123",
						},
						Spec: v1.PodSpec{
							Volumes: []v1.Volume{
								{
									Name: "volume-0",
									VolumeSource: v1.VolumeSource{
										HostPath: &v1.HostPathVolumeSource{},
									},
								},
							},
						},
					},
				},
			}, NodeInfo{}, nil),
			testScenario: func(acc *metricDataAccumulator) {
				podStats := &stats.PodStats{
					PodRef: stats.PodReference{
						UID: "pod-uid-123",
					},
				}
				volumeStats := &stats.VolumeStats{
					Name: "volume-1",
					FsStats: stats.FsStats{
						AvailableBytes: uint64Ptr(10),
						CapacityBytes:  uint64Ptr(20),
					},
				}

				acc.volumeStats(podStats, volumeStats)
			},
			numMDs:        0,
			droppedPoints: 2,
			errMessages: []string{
				`failed to fetch metadata for volume "volume-1" in pod ""`,
			},
		},
		{
			name: "Fails to get volume metadata - metadata from PVC",
			metricGroupsToCollect: map[MetricGroup]bool{
				VolumeMetricGroup: true,
			},
			metadata: NewMetadata([]MetadataLabel{MetadataLabelVolumeType}, &v1.PodList{
				Items: []v1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{
							UID: "pod-uid-123",
						},
						Spec: v1.PodSpec{
							Volumes: []v1.Volume{
								{
									Name: "volume-0",
									VolumeSource: v1.VolumeSource{
										PersistentVolumeClaim: &v1.PersistentVolumeClaimVolumeSource{
											ClaimName: "claim",
										},
									},
								},
							},
						},
					},
				},
			}, NodeInfo{}, nil),
			detailedPVCLabelsSetterOverride: func(*metadata.ResourceBuilder, string, string, string) error {
				// Mock failure cases.
				return errors.New("")
			},
			testScenario: func(acc *metricDataAccumulator) {
				podStats := &stats.PodStats{
					PodRef: stats.PodReference{
						UID: "pod-uid-123",
					},
				}
				volumeStats := &stats.VolumeStats{
					Name: "volume-0",
					FsStats: stats.FsStats{
						AvailableBytes: uint64Ptr(10),
						CapacityBytes:  uint64Ptr(20),
					},
				}

				acc.volumeStats(podStats, volumeStats)
			},
			numMDs:        0,
			droppedPoints: 2,
			errMessages: []string{
				`failed to fetch metadata for volume "volume-0" in pod ""`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.metadata.DetailedPVCResourceSetter = tt.detailedPVCLabelsSetterOverride
			acc := metricDataAccumulator{
				metadata:              tt.metadata,
				metricGroupsToCollect: tt.metricGroupsToCollect,
				mbs: &metadata.MetricsBuilders{
					NodeMetricsBuilder:      metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
					PodMetricsBuilder:       metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
					ContainerMetricsBuilder: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
					OtherMetricsBuilder:     metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
				},
			}

			tt.testScenario(&acc)

			assert.Len(t, acc.m, tt.numMDs)
			assert.Equal(t, tt.droppedPoints, acc.droppedPoints)
			require.Len(t, acc.errs, len(tt.errMessages))
			for i, msg := range tt.errMessages {
				assert.ErrorContains(t, acc.errs[i], msg)
			}
		})
	}
}

func TestNilHandling(t *testing.T) {
	acc := metricDataAccumulator{
		metricGroupsToCollect: map[MetricGroup]bool{
			PodMetricGroup:       true,
			NodeMetricGroup:      true,
			ContainerMetricGroup: true,
			VolumeMetricGroup:    true,
		},
		mbs: &metadata.MetricsBuilders{
			NodeMetricsBuilder:      metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
			PodMetricsBuilder:       metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
			ContainerMetricsBuilder: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
			OtherMetricsBuilder:     metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
		},
	}
	assert.NotPanics(t, func() {
		acc.nodeStats(stats.NodeStats{})
	})
	assert.NotPanics(t, func() {
		acc.podStats(&stats.PodStats{})
	})
	assert.NotPanics(t, func() {
		acc.containerStats(&stats.PodStats{}, &stats.ContainerStats{})
	})
	assert.NotPanics(t, func() {
		acc.volumeStats(&stats.PodStats{}, &stats.VolumeStats{})
	})
}

func uint64Ptr(v uint64) *uint64 {
	return &v
}
