## 1. Topology reads

- [x] 1.1 Failing tests: the ten query strings, the same graph from aggregated and from whole rows, every listed label read
- [x] 1.2 Render the ten families as an aggregation over the labels their readers use
- [x] 1.3 Make the pod address independent of row order, and keep the latest copy of a duplicate last-seen row

## 2. Node detail

- [x] 2.1 Failing tests: steps from the list, an evaluation before the instant asked for, stores that disagree, a failed and a stalled list
- [x] 2.2 One subquery per query; the list of missing steps; the condition by time
- [x] 2.3 Keep figures without a sample in the window unknown, and the 5000-container bound as it was
- [x] 2.4 Compare the answers of both versions on a real VictoriaMetrics: gaps, restarts, two stores, windows ending now

## 3. Decoding

- [x] 3.1 Failing tests and a fuzz test: the same outcome as the client library
- [x] 3.2 Decode plain rows in one pass and leave every other answer to the library

## 4. Contract

- [x] 4.1 Raise `kubegraph.BodyVersion`; `docs/BREAKING.md`, the routing and metrics documents, both READMEs, the rules and `CLAUDE.md`
- [x] 4.2 `make ci`, the integration suite, and the oldest Go toolchain an embedder may use
