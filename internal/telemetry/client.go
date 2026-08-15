/*
Copyright 2026.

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

package telemetry

import (
	"context"
	"reflect"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// InstrumentClient decorates a controller-runtime client with child spans for
// Kubernetes API operations. Controllers can keep their business branches
// focused on desired-state decisions instead of tracing boilerplate.
func InstrumentClient(base client.Client, telemetry *Telemetry) client.Client {
	if base == nil || telemetry == nil {
		return base
	}
	return &instrumentedClient{Client: base, telemetry: telemetry}
}

type instrumentedClient struct {
	client.Client
	telemetry *Telemetry
}

var _ client.Client = (*instrumentedClient)(nil)

func (c *instrumentedClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	attrs := append(objectAttributes(obj),
		attribute.String("k8s.resource.namespace", key.Namespace),
		attribute.String("k8s.resource.name", key.Name),
	)
	return c.observe(ctx, "k8s.client.get", attrs, func(ctx context.Context) error {
		return c.Client.Get(ctx, key, obj, opts...)
	})
}

func (c *instrumentedClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return c.observe(ctx, "k8s.client.list", objectAttributes(list), func(ctx context.Context) error {
		return c.Client.List(ctx, list, opts...)
	})
}

func (c *instrumentedClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	return c.observe(ctx, "k8s.client.create", objectAttributes(obj), func(ctx context.Context) error {
		return c.Client.Create(ctx, obj, opts...)
	})
}

func (c *instrumentedClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	return c.observe(ctx, "k8s.client.update", objectAttributes(obj), func(ctx context.Context) error {
		return c.Client.Update(ctx, obj, opts...)
	})
}

func (c *instrumentedClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	return c.observe(ctx, "k8s.client.patch", objectAttributes(obj), func(ctx context.Context) error {
		return c.Client.Patch(ctx, obj, patch, opts...)
	})
}

func (c *instrumentedClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	return c.observe(ctx, "k8s.client.delete", objectAttributes(obj), func(ctx context.Context) error {
		return c.Client.Delete(ctx, obj, opts...)
	})
}

func (c *instrumentedClient) DeleteAllOf(ctx context.Context, obj client.Object, opts ...client.DeleteAllOfOption) error {
	return c.observe(ctx, "k8s.client.delete_all", objectAttributes(obj), func(ctx context.Context) error {
		return c.Client.DeleteAllOf(ctx, obj, opts...)
	})
}

func (c *instrumentedClient) Status() client.SubResourceWriter {
	return c.SubResource("status")
}

func (c *instrumentedClient) SubResource(subResource string) client.SubResourceClient {
	return &instrumentedSubResourceClient{
		client:      c.Client,
		telemetry:   c.telemetry,
		subResource: subResource,
	}
}

type instrumentedSubResourceClient struct {
	client      client.Client
	telemetry   *Telemetry
	subResource string
}

var _ client.SubResourceClient = (*instrumentedSubResourceClient)(nil)

func (c *instrumentedSubResourceClient) Get(ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceGetOption) error {
	return c.observe(ctx, "get", obj, func(ctx context.Context) error {
		return c.client.SubResource(c.subResource).Get(ctx, obj, subResource, opts...)
	})
}

func (c *instrumentedSubResourceClient) Create(ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceCreateOption) error {
	return c.observe(ctx, "create", obj, func(ctx context.Context) error {
		return c.client.SubResource(c.subResource).Create(ctx, obj, subResource, opts...)
	})
}

func (c *instrumentedSubResourceClient) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	return c.observe(ctx, "update", obj, func(ctx context.Context) error {
		return c.client.SubResource(c.subResource).Update(ctx, obj, opts...)
	})
}

func (c *instrumentedSubResourceClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	return c.observe(ctx, "patch", obj, func(ctx context.Context) error {
		return c.client.SubResource(c.subResource).Patch(ctx, obj, patch, opts...)
	})
}

func (c *instrumentedSubResourceClient) observe(ctx context.Context, operation string, obj client.Object, fn func(context.Context) error) error {
	attrs := append(objectAttributes(obj), attribute.String("k8s.subresource", c.subResource))
	return c.telemetry.observe(ctx, "k8s.client.subresource."+operation, attrs, fn)
}

func (c *instrumentedClient) observe(ctx context.Context, name string, attrs []attribute.KeyValue, fn func(context.Context) error) error {
	return c.telemetry.observe(ctx, name, attrs, fn)
}

func (t *Telemetry) observe(ctx context.Context, name string, attrs []attribute.KeyValue, fn func(context.Context) error) error {
	ctx, span := t.tracer.Start(ctx, name)
	span.SetAttributes(attrs...)
	err := fn(ctx)
	if err != nil && !apierrors.IsNotFound(err) {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
	return err
}

func objectAttributes(obj runtime.Object) []attribute.KeyValue {
	if obj == nil {
		return nil
	}

	attrs := []attribute.KeyValue{
		attribute.String("k8s.resource.kind", objectKind(obj)),
	}
	if named, ok := obj.(client.Object); ok {
		if named.GetNamespace() != "" {
			attrs = append(attrs, attribute.String("k8s.resource.namespace", named.GetNamespace()))
		}
		if named.GetName() != "" {
			attrs = append(attrs, attribute.String("k8s.resource.name", named.GetName()))
		}
	}
	return attrs
}

func objectKind(obj runtime.Object) string {
	if kind := obj.GetObjectKind().GroupVersionKind().Kind; kind != "" {
		return strings.TrimSuffix(kind, "List")
	}

	typ := reflect.TypeOf(obj)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return strings.TrimSuffix(typ.Name(), "List")
}
