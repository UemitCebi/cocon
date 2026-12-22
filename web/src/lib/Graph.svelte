<script lang="ts">
  import {
    SvelteFlow,
    Position,
    MarkerType,
    Background,
    Controls,
  } from "@xyflow/svelte";
  import "@xyflow/svelte/dist/style.css";
  import { graphlib, layout } from "@dagrejs/dagre";
  import type { Model } from "./api";
  let {
    definition,
    runs = [],
    select,
  }: {
    definition: Model["Definition"];
    runs?: Model["NodeRunSummary"][];
    select?: (id: string) => void;
  } = $props();
  let chart = $derived.by(() => {
    const graph = new graphlib.Graph()
      .setGraph({ rankdir: "LR", ranksep: 75 })
      .setDefaultEdgeLabel(() => ({}));
    const ids = new Map(definition.nodes.map((n, i) => [n.id, "v" + i]));
    for (const key of ids.values())
      graph.setNode(key, { width: 180, height: 76 });
    const edges = definition.connections.flatMap((c, i) => {
      const source = ids.get(c.from),
        target = ids.get(c.to);
      if (!source || !target) return [];
      graph.setEdge(source, target);
      return [
        {
          id: "e" + i,
          source,
          target,
          markerEnd: { type: MarkerType.ArrowClosed },
          label: c.fromPort === "main" ? "" : c.fromPort,
        },
      ];
    });
    layout(graph);
    const nodes = definition.nodes.map((n) => {
      const id = ids.get(n.id)!;
      const { x, y } = graph.node(id);
      const status = runs.find((r) => r.nodeId === n.id)?.status;
      return {
        id,
        position: { x, y },
        data: { label: (n.name || n.id) + " · " + (status ?? n.type) },
        sourcePosition: Position.Right,
        targetPosition: Position.Left,
      };
    });
    return { nodes, edges };
  });
</script>

<div class="graph">
  <SvelteFlow
    nodes={chart.nodes}
    edges={chart.edges}
    fitView
    fitViewOptions={{ maxZoom: 1.15 }}
    nodesDraggable={false}
    nodesConnectable={false}
    elementsSelectable={false}
    onnodeclick={({ node }) =>
      select?.(definition.nodes[Number(node.id.slice(1))].id)}
  >
    <Background /><Controls showLock={false} />
  </SvelteFlow>
</div>
