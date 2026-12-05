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

package virtualpods

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
)

var _ = Describe("Infeasible", func() {
	key := types.NamespacedName{Namespace: "default", Name: "buffer"}

	It("should only trust a result computed against the same fingerprint", func() {
		cache := NewVirtualPodCache(nil)
		cache.SetInfeasible(key, true, "before")
		Expect(cache.IsInfeasible(key, "before")).To(BeTrue())
		Expect(cache.IsInfeasible(key, "after")).To(BeFalse())
	})
	It("should forget the result when the buffer is feasible again or removed", func() {
		cache := NewVirtualPodCache(nil)
		cache.SetInfeasible(key, true, "fp")
		cache.SetInfeasible(key, false, "fp")
		Expect(cache.IsInfeasible(key, "fp")).To(BeFalse())
		cache.SetInfeasible(key, true, "fp")
		cache.RemoveEntry(key)
		Expect(cache.IsInfeasible(key, "fp")).To(BeFalse())
	})
})
