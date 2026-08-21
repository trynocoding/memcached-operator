ARG MEMCACHED_IMAGE=memcached:1.6.38-alpine
FROM ${MEMCACHED_IMAGE}

# Build a single-platform wrapper so `kind load docker-image` also works with
# Docker installations that store a pulled multi-platform image as an index.
LABEL org.example.memcached-operator.e2e-operand="true"
