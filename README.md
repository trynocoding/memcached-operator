# Memcached Operator OLM Demo

这是一个可运行的 Operator SDK/OLM 演示项目。它包含 Memcached 自定义资源与控制器、两个发布版本的 bundle、file-based catalog（FBC），以及通过 `CatalogSource` 和 `Subscription` 完成 `v0.0.1 -> v0.0.2` 自动升级所需的部署清单。

## 快速验证

```bash
make test
make test-e2e
operator-sdk bundle validate ./bundle
make catalog-validate

kubectl apply -f deploy/olm/catalogsource.yaml
kubectl apply -f deploy/olm/operator.yaml
kubectl apply -n memcached-demo -f config/samples/cache_v1alpha1_memcached.yaml
```

完整的镜像制作、OLM 部署、升级验证、组件分工和 Kubebuilder Operator 迁移清单见 [docs/olm-demo-guide.md](docs/olm-demo-guide.md)。

OpenTelemetry 的 Trace、业务 Metrics、Collector、Jaeger 和 Kubernetes 验证见 [docs/opentelemetry-guide.md](docs/opentelemetry-guide.md)。

Ginkgo/Gomega 基础、envtest 与 E2E 的边界、隔离 Kind 实践和复杂 Operator 场景设计见 [docs/ginkgo-e2e-guide.md](docs/ginkgo-e2e-guide.md)。

## 发布镜像

- Operator：`docker.io/rune32bit/memcached-operator:v0.0.1`、`v0.0.2`
- Bundle：`docker.io/rune32bit/memcached-operator-bundle:v0.0.1`、`v0.0.2`
- Catalog：`docker.io/rune32bit/memcached-operator-catalog:v0.0.1`

## License

Apache License 2.0。
