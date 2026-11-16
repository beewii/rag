# Implementation overview

## Purpose

This directory holds the implementation plan of the document capabilities of
RAG. This page is the high-level view only: the epics, the main building
blocks, and the order in which they are delivered.

Nothing here is a detailed implementation decision. Each epic gets its own
review, where its choices are discussed and settled, and its own page in this
directory. Until an epic confirms a change, [the product vision](../product-vision.md)
and the repository guidance stay normative.

## Starting point

The foundation provides tenants, organizations, members, teams,
authentication, provisioning, audit, and resource lifecycle. The MVP scope of
epics 1 to 7 is built on top of it; epic 8 is decided and built next.

The plan builds on these components:

- **amoxtli**: the search engine library (hybrid full-text and vector search,
  ingestion, sections).
- **indecis**: local CPU models; `indecis-serve` exposes the embedding model
  over an OpenAI-compatible endpoint.
- **indecis-ocr**: text extraction from PDF files and scanned pages.
- **Xolo**: the model gateway of the ecosystem.
- **Chat**: the conversation application, first consumer of RAG.

The interface follows the Apps BeeWii v2 design system and the MVP design
canvas (sources, source catalog, sync runs, collections, collection documents,
collection access, indexing; connections after the MVP).

## Overview

```
External sources         RAG                                        Consumers
(S3, SMB, Drive, ...)
        |          +-----------------------------------------+
        |  read    | Connectors -> Synchronization           |
        +--------->|      -> Catalog (metadata)              |      Web interface
                   |      -> Extraction (indecis-ocr)        |----> (admin, search)
                   |      -> Indexing (amoxtli)              |
   indecis-serve <-|           embeddings                    |----> REST API  --> Chat
                   |                                         |
                   | Collections and access -> Search        |----> MCP server --> Xolo, agents
                   +-----------------------------------------+                     (after the MVP)
```

- The existing modular monolith is kept: one core package per context, with
  adapters around it.
- A source file is never kept. RAG keeps metadata and indexes.
- Every response goes through the same core services and the same access
  control, whatever the entry point.
- RAG has no chat interface. Chat owns conversations.

## Epics

| # | Epic | Goal | Design canvas screens |
| --- | --- | --- | --- |
| 1 | Indexing foundation | Integrate amoxtli and vector-capable PostgreSQL into the multi-tenant foundation | - |
| 2 | Sources and connectors | Declare a storage space; define an extensible connector contract | Sources, Add source |
| 3 | Synchronization and catalog | Keep document metadata up to date by polling; provider events come later | Source catalog, Sync runs |
| 4 | Extraction | Obtain the text of documents, including through OCR | Document states, OCR badge |
| 5 | Indexing | Split, embed, and index content; track the state of each document | Indexing |
| 6 | Collections and access | Group documents and grant access to members and teams | Collections, Collection documents, Collection access |
| 7 | Search in RAG | Search the catalog and the content from the interface | Search |
| 8 | Exposure | Retrieval REST API for Chat, the Chat integration, and an MCP server on the same services | - (Connections after the MVP) |
| 9 | Operations | Audit, purge, observability, backup, non-leak tests | - |
| 10 | Quality | Measured retrieval quality gains (per-tenant tuning, local judge) | Later |

## Proposed order

1. Epics 1 to 5 on a first connector: a connected storage space and its
   indexed catalog.
2. Epics 6 and 7: collections, access, and search in the interface.
3. Epic 8: REST API, MCP server, and the Chat integration.
4. The following connectors.
5. Epic 9 runs alongside from the first step; epic 10 starts after the pilot.

## Topics to settle, per epic

The orientations below were expressed during the framing discussion. They are
not decisions: each one is reviewed and confirmed in the review of its epic.

| Epic | Topics | Orientation expressed |
| --- | --- | --- |
| 1 | Index isolation between tenants and organizations; database | Settled: [epic 1 review](01-indexing-foundation.md) |
| 2 | Connectors of the first batch; storage of source credentials | Settled: [epic 2 review](02-sources-and-connectors.md) |
| 3 | Change detection, provider notifications, removal rule | Settled: [epic 3 review](03-synchronization-and-catalog.md) |
| 4 | Supported formats, maturity of indecis-ocr, transient processing | Settled: [epic 4 review](04-extraction.md) |
| 5 | Source of embeddings; indexing profiles; work queue | Settled: [epic 5 review](05-indexing.md) |
| 6 | Access model (collection grants or identity-provider groups) | Settled: [epic 6 review](06-collections-and-access.md) |
| 7 | Search scope; persisted text for snippets | Settled: [epic 7 review](07-search.md) |
| 8 | Answer generation in RAG; contract for Chat; authentication of external clients; identity toward Xolo | Settled: [epic 8 review](08-exposure.md) |
| 9 | Retention, counters, logging | - |

## How this directory evolves

Each epic review produces a page `NN-<epic>.md` here, with its scope, its
choices, and its exit criteria. The same change updates
[the product vision](../product-vision.md), `README.md`, and `AGENTS.md` for
the choices confirmed at that point, and only those.
