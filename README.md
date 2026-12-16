# NextOps

**AI-Driven Infrastructure Management Platform**

NextOps is an AI-powered infrastructure management platform that automatically receives Alertmanager alerts, performs root cause analysis (RCA) using intelligent agents, and produces structured reports. It also provides a chat interface for users to inspect infrastructure state interactively.

---

## Table of Contents

- [Features](#features)
- [Architecture](#architecture)
- [How It Works](#how-it-works)
- [Requirements](#requirements)
- [Installation](#installation)
- [Configuration](#configuration)
- [API Reference](#api-reference)
- [Project Structure](#project-structure)
- [Development](#development)
- [Troubleshooting](#troubleshooting)

---

## Features

- **🤖 Intelligent Agents** — Leader orchestrator + Investigator workers powered by LLM
- **📨 Alertmanager Ingestion** — Webhook receiver with fingerprint-based dedup and burst detection for alert storms
- **🔌 MCP Integration** — Connects to Prometheus, Docker, Kubernetes, ELK via Model Context Protocol
- **🧠 Multi-Source RCA** — Correlates evidence across multiple sources for accurate root cause analysis
- **🛡️ Read-Only by Default** — All workers are read-only; every write operation is blocked
- **💾 Persistence** — Investigations stored in PostgreSQL with JSONB structure
- **💬 Chat SSE** — Streaming chat interface with Redis-backed memory
- **🌐 Language-Aware** — Reports generated in the input language (Persian/English)
- **📊 REST API** — Ready-made endpoints for dashboards

---

## Architecture

### High-Level Overview

```mermaid
flowchart TB
    subgraph external["🌐 External Systems"]
        AM[Alertmanager]
        UI[Next.js UI]
        User[👤 User]
    end

    subgraph nextops["⚙️ NextOps"]
        direction TB

        subgraph cmd["cmd/"]
            Webhook["/webhook/alertmanager"]
            Chat["/api/v1/chat/stream"]
            API["/api/v1/*"]
        end

        subgraph ingest["internal/ingest"]
            Dedup[Deduplicator]
            Burst[BurstDetector]
            Grouper[Grouper]
            Queue[Queue Pool]
        end

        subgraph agent["internal/agent"]
            Leader[Leader Orchestrator]
            Worker1[project-iam-investigator]
            Worker2[project-ai-investigator]
        end

        subgraph storage["Storage"]
            PG[(PostgreSQL<br/>investigations)]
            RD[(Redis<br/>chat sessions)]
        end
    end

    subgraph mcp["🔌 MCP Servers"]
        Prom[prometheus-mcp]
        Docker[docker-mcp]
        K8s[k8s-mcp]
        ELK[elk-mcp]
        IAM[project-iam]
    end

    LLM[🧠 LLM<br/>gapgpt-qwen]

    AM -->|POST /webhook| Webhook
    User -->|SSE| Chat
    UI -->|REST| API

    Webhook --> Dedup --> Burst --> Grouper --> Queue
    Queue --> Leader

    Chat --> Leader
    Chat --> RD

    Leader -->|delegate_task| Worker1
    Leader -->|delegate_task| Worker2

    Worker1 --> IAM
    Worker2 --> Prom
    Worker2 --> Docker
    Worker2 -.->|optional| K8s
    Worker2 -.->|optional| ELK

    Leader -.-> LLM
    Worker1 -.-> LLM
    Worker2 -.-> LLM

    Queue --> PG
    API --> PG

    classDef new fill:#e1f5ff,stroke:#0066cc
    classDef worker fill:#f0f9ff,stroke:#0099ff
    classDef storage fill:#f5f5f5,stroke:#666
    classDef external fill:#fff5e6,stroke:#ff9900

    class Leader new
    class Worker1,Worker2 worker
    class PG,RD storage
    class AM,UI,User external