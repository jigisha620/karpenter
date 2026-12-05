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

package provisioning_test

import (
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"

	autoscalingv1beta1 "sigs.k8s.io/karpenter/pkg/apis/autoscaling/v1beta1"
	"sigs.k8s.io/karpenter/pkg/operator/options"
	"sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"
)

var _ = Describe("CapacityBuffer status", func() {
	It("should keep provisioning when a deleted buffer still has virtual pods in the cache", func() {
		ctx = options.ToContext(ctx, test.Options(test.OptionsFields{FeatureGates: test.FeatureGates{CapacityBuffer: new(true)}}))
		ExpectApplied(ctx, env.Client, test.NodePool(), test.CapacityBuffer(autoscalingv1beta1.CapacityBuffer{Spec: autoscalingv1beta1.CapacityBufferSpec{
			PodTemplateRef: &autoscalingv1beta1.LocalObjectRef{Name: "existing"},
			Replicas:       new(int32(1)),
		}}))
		deleted := test.ReadyBuffer("deleted", 1)
		virtualPodCache.GetAll(ctx)
		virtualPodCache.UpdateEntry(deleted, corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:      "app",
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1000")}}},
		}}})
		DeferCleanup(func() {
			virtualPodCache.RemoveEntry(types.NamespacedName{Namespace: deleted.Namespace, Name: deleted.Name})
		})

		var reconciled atomic.Bool
		wg := sync.WaitGroup{}
		wg.Go(func() {
			defer GinkgoRecover()
			Eventually(func() bool { return env.Clock.HasWaiters() }, time.Second).Should(BeTrue())
			prov.Trigger(deleted.UID)
			Eventually(func() bool {
				env.Clock.Step(time.Second)
				return reconciled.Load()
			}, 10*time.Second, 10*time.Millisecond).Should(BeTrue())
		})
		ExpectSingletonReconciled(ctx, prov)
		reconciled.Store(true)
		wg.Wait()
	})
})
