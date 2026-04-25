# Golem

Golem is a planned lightweight Go language server focused on fast editing paths
for large repositories. The design favors demand-driven incremental queries,
small cacheable summaries, and package-local work before falling back to heavier
semantic operations.

The initial architecture and implementation plan live in
[docs/golem-go-language-server.md](docs/golem-go-language-server.md).
