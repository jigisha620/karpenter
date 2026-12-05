/*
Copyright The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package scheduling_test

import (
	"reflect"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/cloudprovider/fake"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning/scheduling"
	"sigs.k8s.io/karpenter/pkg/events"
	"sigs.k8s.io/karpenter/pkg/operator/injection"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	"sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"
)

var _ = Describe("AssumeAvailability", func() {
	var nodePool *v1.NodePool
	var small, large *cloudprovider.InstanceType

	newType := func(name, cpu string, opts ...fake.InstanceTypeOptions) *cloudprovider.InstanceType {
		return fake.NewInstanceType(name, append([]fake.InstanceTypeOptions{fake.WithResources(corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse("64Gi"),
		})}, opts...)...)
	}
	pod := func(requests corev1.ResourceList) *corev1.Pod {
		return test.UnschedulablePod(test.PodOptions{ResourceRequirements: corev1.ResourceRequirements{Requests: requests}})
	}
	cpu := func(q string) corev1.ResourceList {
		return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(q)}
	}
	fails := func(p *corev1.Pod) bool {
		GinkgoHelper()
		s, err := prov.NewScheduler(ctx, []*corev1.Pod{p}, nil, nil, scheduling.AssumeAvailability)
		Expect(err).ToNot(HaveOccurred())
		results, err := s.Solve(injection.WithControllerName(ctx, "capacitybuffer"), []*corev1.Pod{p})
		Expect(err).ToNot(HaveOccurred())
		_, failed := results.PodErrors[p]
		return failed
	}

	BeforeEach(func() {
		cloudProvider.Reset()
		small = newType("small", "2")
		large = newType("large", "16")
		cloudProvider.InstanceTypes = []*cloudprovider.InstanceType{small, large}
		nodePool = test.NodePool()
	})

	It("should copy every exported InstanceType field", func() {
		t := reflect.TypeFor[cloudprovider.InstanceType]()
		var exported []string
		for field := range t.Fields() {
			if field.IsExported() {
				exported = append(exported, field.Name)
			}
		}
		Expect(exported).To(ConsistOf("Name", "Requirements", "Offerings", "Capacity", "VolumeAttachmentLimits", "DynamicResources", "AttributeBindings", "Overhead"),
			"a new InstanceType field must also be copied by AssumeAvailability in NewScheduler")
	})
	It("should fail a pod bigger than every instance type", func() {
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(fails(pod(cpu("100")))).To(BeTrue())
	})
	It("should schedule a pod whose fitting instance type is out of capacity", func() {
		for _, o := range large.Offerings {
			o.Available = false
		}
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(fails(pod(cpu("8")))).To(BeFalse())
		Expect(large.Offerings[0].Available).To(BeFalse())
	})
	It("should schedule a pod when every instance type is out of capacity", func() {
		for _, it := range []*cloudprovider.InstanceType{small, large} {
			for _, o := range it.Offerings {
				o.Available = false
			}
		}
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(fails(pod(cpu("8")))).To(BeFalse())
	})
	It("should fail a pod when only offerings that aren't Compatible would fit", func() {
		for _, o := range large.Offerings {
			o.Available = false
			o.Compatible = false
		}
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(fails(pod(cpu("8")))).To(BeTrue())
	})
	It("should ignore NodePool limits", func() {
		nodePool.Spec.Limits = v1.Limits{corev1.ResourceCPU: resource.MustParse("0")}
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(fails(pod(cpu("8")))).To(BeFalse())
	})
	It("should fail a pod that doesn't tolerate the NodePool's taint", func() {
		nodePool.Spec.Template.Spec.Taints = []corev1.Taint{{Key: "gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}}
		ExpectApplied(ctx, env.Client, nodePool)
		Expect(fails(pod(cpu("1")))).To(BeTrue())
	})
	It("should not publish events", func() {
		nodePool.Spec.Template.Spec.Requirements = []v1.NodeSelectorRequirementWithMinValues{
			{Key: corev1.LabelInstanceTypeStable, Operator: corev1.NodeSelectorOpIn, Values: []string{"does-not-exist"}},
		}
		ExpectApplied(ctx, env.Client, nodePool)
		published := func(opts ...scheduling.Options) int {
			GinkgoHelper()
			recorder := record.NewFakeRecorder(10)
			withRecorder := provisioning.NewProvisioner(env.Client, events.NewRecorder(recorder), cloudProvider, cluster, env.Clock, deviceallocation.NewController(env.Client), virtualpods.NewVirtualPodCache(env.Client), nil)
			_, err := withRecorder.NewScheduler(ctx, []*corev1.Pod{pod(cpu("1"))}, nil, nil, opts...)
			Expect(err).ToNot(HaveOccurred())
			return len(recorder.Events)
		}
		Expect(published()).To(Equal(1))
		Expect(published(scheduling.AssumeAvailability)).To(BeZero())
	})
	It("should ignore existing pods' anti-affinity", func() {
		affLabels := map[string]string{"security": "s2"}
		anti := []corev1.PodAffinityTerm{{LabelSelector: &metav1.LabelSelector{MatchLabels: affLabels}, TopologyKey: corev1.LabelTopologyZone}}
		var existing []*corev1.Pod
		for _, zone := range []string{"test-zone-1", "test-zone-2", "test-zone-3"} {
			existing = append(existing, test.UnschedulablePod(test.PodOptions{
				ResourceRequirements: corev1.ResourceRequirements{Requests: cpu("2")},
				PodAntiRequirements:  anti,
				NodeSelector:         map[string]string{corev1.LabelTopologyZone: zone},
			}))
		}
		ExpectApplied(ctx, env.Client, nodePool)
		ExpectProvisioned(ctx, env.Client, cluster, cloudProvider, prov, existing...)
		for _, p := range existing {
			node := ExpectScheduled(ctx, env.Client, p)
			ExpectReconcileSucceeded(ctx, nodeStateController, client.ObjectKeyFromObject(node))
			ExpectReconcileSucceeded(ctx, podStateController, client.ObjectKeyFromObject(p))
		}
		affPod := test.UnschedulablePod(test.PodOptions{ObjectMeta: metav1.ObjectMeta{Labels: affLabels}})
		s, err := prov.NewScheduler(ctx, []*corev1.Pod{affPod}, nil, nil)
		Expect(err).ToNot(HaveOccurred())
		results, err := s.Solve(injection.WithControllerName(ctx, "capacitybuffer"), []*corev1.Pod{affPod})
		Expect(err).ToNot(HaveOccurred())
		Expect(results.PodErrors).To(HaveKey(affPod))
		Expect(fails(affPod)).To(BeFalse())
	})
	Context("offering overrides", func() {
		var sandbox *cloudprovider.InstanceType
		BeforeEach(func() {
			sandbox = newType("sandbox", "16")
			for _, o := range sandbox.Offerings {
				o.CapacityOverride = corev1.ResourceList{"example.com/sandbox": resource.MustParse("2")}
				o.Available = false
			}
			cloudProvider.InstanceTypes = []*cloudprovider.InstanceType{small, sandbox}
			ExpectApplied(ctx, env.Client, nodePool)
		})
		It("should schedule a pod that fits an override offering that's out of capacity", func() {
			Expect(fails(pod(corev1.ResourceList{"example.com/sandbox": resource.MustParse("1")}))).To(BeFalse())
		})
		It("should fail a pod too big for every override offering", func() {
			Expect(fails(pod(corev1.ResourceList{"example.com/sandbox": resource.MustParse("4")}))).To(BeTrue())
		})
	})
})
