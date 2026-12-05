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

package capacitybuffer

import (
	"fmt"

	"github.com/awslabs/operatorpkg/status"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	autoscalingv1beta1 "sigs.k8s.io/karpenter/pkg/apis/autoscaling/v1beta1"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider/fake"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/events"
	"sigs.k8s.io/karpenter/pkg/operator/options"
	"sigs.k8s.io/karpenter/pkg/state/prediction"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	"sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"
	testv1alpha1 "sigs.k8s.io/karpenter/pkg/test/v1alpha1"
)

var _ = Describe("Infeasibility check", func() {
	var cloudProvider *fake.CloudProvider
	var prov *provisioning.Provisioner
	var ctrl *Controller
	var nodePool *karpv1.NodePool
	var nodeClass *testv1alpha1.TestNodeClass
	var cache *virtualpods.Cache

	spec := func(cpu string) v1.PodTemplateSpec {
		return v1.PodTemplateSpec{Spec: v1.PodSpec{Containers: []v1.Container{{
			Name:      "app",
			Image:     "pause",
			Resources: v1.ResourceRequirements{Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse(cpu)}},
		}}}}
	}

	BeforeEach(func() {
		ctx = options.ToContext(ctx, test.Options())
		cloudProvider = fake.NewCloudProvider()
		cache = virtualpods.NewVirtualPodCache(env.Client)
		prov = provisioning.NewProvisioner(env.Client, events.NewRecorder(&record.FakeRecorder{}), cloudProvider,
			state.NewCluster(env.Clock, env.Client, cloudProvider), env.Clock, deviceallocation.NewController(env.Client), cache, prediction.NewStore(env.Client))
		ctrl = NewController(env.Client, prov, cache)
		nodeClass = test.NodeClass(testv1alpha1.TestNodeClass{})
		nodePool = test.NodePool()
		nodePool.Spec.Template.Spec.NodeClassRef.Name = nodeClass.Name
		nodePool.StatusConditions().SetTrue(status.ConditionReady)
		ExpectApplied(ctx, env.Client, nodeClass, nodePool)
	})

	It("should report a buffer bigger than every instance type", func() {
		infeasible, fingerprint := ctrl.infeasible(ctx, test.ReadyBuffer("buffer", 2), spec("1000"))
		Expect(infeasible).To(BeTrue())
		Expect(fingerprint).ToNot(BeEmpty())
	})
	It("should not report a buffer that fits", func() {
		infeasible, _ := ctrl.infeasible(ctx, test.ReadyBuffer("buffer", 2), spec("1"))
		Expect(infeasible).To(BeFalse())
	})
	It("should not report a buffer when a NodePool's instance types can't be loaded", func() {
		cloudProvider.ErrorsForNodePool = map[string]error{nodePool.Name: fmt.Errorf("failed")}
		infeasible, _ := ctrl.infeasible(ctx, test.ReadyBuffer("buffer", 2), spec("1000"))
		Expect(infeasible).To(BeFalse())
	})
	It("should not report a buffer when a NodePool isn't Ready", func() {
		nodePool.StatusConditions().SetFalse(status.ConditionReady, "NotReady", "")
		ready := test.NodePool()
		ready.Spec.Template.Spec.NodeClassRef.Name = nodeClass.Name
		ready.StatusConditions().SetTrue(status.ConditionReady)
		ExpectApplied(ctx, env.Client, nodePool, ready)
		infeasible, _ := ctrl.infeasible(ctx, test.ReadyBuffer("buffer", 2), spec("1000"))
		Expect(infeasible).To(BeFalse())
	})
	It("should store the result in the virtual pod cache when it reconciles a buffer", func() {
		template := &v1.PodTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "buffer-template", Namespace: "default"},
			Template:   spec("1000"),
		}
		buffer := test.CapacityBuffer(autoscalingv1beta1.CapacityBuffer{Spec: autoscalingv1beta1.CapacityBufferSpec{
			PodTemplateRef: &autoscalingv1beta1.LocalObjectRef{Name: template.Name},
			Replicas:       new(int32(2)),
		}})
		ExpectApplied(ctx, env.Client, template, buffer)
		_, err := ctrl.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(buffer)})
		Expect(err).ToNot(HaveOccurred())
		fingerprint, err := prov.NodePoolsFingerprint(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(cache.IsInfeasible(client.ObjectKeyFromObject(buffer), fingerprint)).To(BeTrue())

		template.Template = spec("1")
		ExpectApplied(ctx, env.Client, template)
		_, err = ctrl.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(buffer)})
		Expect(err).ToNot(HaveOccurred())
		Expect(cache.IsInfeasible(client.ObjectKeyFromObject(buffer), fingerprint)).To(BeFalse())
	})
	It("should change the fingerprint when a NodeClass or NodePool changes", func() {
		before, err := prov.NodePoolsFingerprint(ctx)
		Expect(err).ToNot(HaveOccurred())
		nodeClass.Spec.Tags = map[string]string{"changed": "true"}
		ExpectApplied(ctx, env.Client, nodeClass)
		afterNodeClass, err := prov.NodePoolsFingerprint(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(afterNodeClass).ToNot(Equal(before))
		nodePool.Spec.Template.Labels = map[string]string{"changed": "true"}
		ExpectApplied(ctx, env.Client, nodePool)
		afterNodePool, err := prov.NodePoolsFingerprint(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(afterNodePool).ToNot(Equal(afterNodeClass))
	})
})
