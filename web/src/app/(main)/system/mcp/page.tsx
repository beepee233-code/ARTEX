"use client";
import * as React from "react";

import { PlusIcon, RefreshCwIcon, ServerIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { useUITranslation } from "@/i18n/use-ui-translation";
import { api } from "@/lib/api";
import type { Agent, MCPServer, MCPTool } from "@/lib/types";

type Transport = "stdio" | "http" | "sse";
type FormState = {
  name: string;
  transport: Transport;
  command: string;
  args: string;
  url: string;
  env: string;
  insecure: boolean;
};
const emptyForm: FormState = {
  name: "",
  transport: "stdio",
  command: "",
  args: "",
  url: "",
  env: "",
  insecure: false,
};

type MCPPreset = {
  name: string;
  title: string;
  description: string;
  transport: Transport;
  command?: string;
  args?: string;
  url?: string;
  requires?: string; // 运行前提提示
};

const mcpPresets: MCPPreset[] = [
  {
    name: "playwright",
    title: "Playwright 浏览器",
    description: "浏览器自动化：真实渲染页面、截图、读取 DOM、填表单。",
    transport: "stdio",
    command: "npx",
    args: "@playwright/mcp@latest --headless --no-sandbox",
    requires: "镜像已内置；裸机需 node ≥ 20",
  },
  {
    name: "chrome-devtools",
    title: "Chrome DevTools",
    description: "Chrome 原生调试协议：性能追踪、网络请求、控制台与 DOM 检查。",
    transport: "stdio",
    command: "npx",
    args: "chrome-devtools-mcp@latest --headless",
    requires: "需本机 Chrome/Chromium",
  },
  {
    name: "burp",
    title: "Burp Suite MCP",
    description: "接 Burp 的代理历史与扫描能力（官方 MCP 扩展）。",
    transport: "sse",
    url: "http://127.0.0.1:9876/sse",
    requires: "需 Burp 安装 MCP 扩展并开启 9876 端口",
  },
  {
    name: "fetch",
    title: "Fetch 网页抓取",
    description: "抓取网页并把正文转成 Markdown 供分析（外部资料、文档）。",
    transport: "stdio",
    command: "uvx",
    args: "mcp-server-fetch",
    requires: "需 uv（pip install uv）",
  },
  {
    name: "sequential-thinking",
    title: "Sequential Thinking",
    description: "分步推理草稿板：把复杂问题拆成可回退的思考链。",
    transport: "stdio",
    command: "npx",
    args: "@modelcontextprotocol/server-sequential-thinking",
    requires: "需 node ≥ 18",
  },
  {
    name: "memory",
    title: "Memory 知识库",
    description: "跨会话持久化的实体/关系记忆（本地 JSON）。",
    transport: "stdio",
    command: "npx",
    args: "@modelcontextprotocol/server-memory",
    requires: "需 node ≥ 18",
  },
  {
    name: "filesystem",
    title: "Filesystem 文件访问",
    description: "读写指定目录下的文件（默认限定任务数据目录）。",
    transport: "stdio",
    command: "npx",
    args: "@modelcontextprotocol/server-filesystem /opt/hysec-artex/data",
    requires: "需 node ≥ 18；路径按需修改",
  },
  {
    name: "hexstrike",
    title: "HexStrike 工具桥",
    description: "桥接 150+ 安全工具（nmap/sqlmap/metasploit/nuclei/ghidra…），AI 统一调度。",
    transport: "stdio",
    command: "python3",
    args: "mcp-servers/hexstrike-ai/hexstrike_mcp.py --server http://127.0.0.1:5000",
    requires: "先把 hexstrike-ai 克隆到 mcp-servers/ 并启动 hexstrike_server.py（:5000）",
  },
  {
    name: "fofa",
    title: "FOFA 资产测绘",
    description: "按域名/证书/端口/指纹搜资产（内置 one-fox 通道与多账号轮换）。",
    transport: "stdio",
    command: "uv",
    args: "--directory mcp-servers/fofa run python fofa.py",
    requires: "需 uv（--with-tools 已装）；环境变量填 FOFA_EMAIL/FOFA_KEY",
  },
  {
    name: "context7",
    title: "Context7 文档检索",
    description: "按库名检索最新官方文档与用法（写 PoC 时查 API）。",
    transport: "stdio",
    command: "npx",
    args: "@upstash/context7-mcp",
    requires: "需 node ≥ 18；高频使用可在环境变量填 API_KEY",
  },
];

export default function MCPPage() {
  const { ui } = useUITranslation();

  const [servers, setServers] = React.useState<MCPServer[]>([]);
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [visibility, setVisibility] = React.useState<Record<number, string[]>>({});

  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<MCPServer | null>(null); // null = add mode
  const [tab, setTab] = React.useState<"config" | "tools">("config");
  const [form, setForm] = React.useState<FormState>(emptyForm);
  const [saving, setSaving] = React.useState(false);
  const [tools, setTools] = React.useState<MCPTool[]>([]);
  const [toolsLoading, setToolsLoading] = React.useState(false);
  const [refreshing, setRefreshing] = React.useState(false);

  const load = React.useCallback(() => {
    api
      .agents()
      .then(setAgents)
      .catch(() => {});
    api
      .mcpServers()
      .then((ss) => {
        setServers(ss);
        ss.forEach((s) =>
          api
            .resourceVisibility("mcp", s.id)
            .then((ids) => setVisibility((v) => ({ ...v, [s.id]: ids })))
            .catch(() => {}),
        );
      })
      .catch(() => {});
  }, []);
  React.useEffect(() => {
    load();
  }, [load]);

  function setF(patch: Partial<FormState>) {
    setForm((f) => ({ ...f, ...patch }));
  }

  function parseEnv(text: string): Record<string, string> {
    const out: Record<string, string> = {};
    for (const line of text.split("\n")) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const idx = trimmed.indexOf("=");
      if (idx > 0) {
        const key = trimmed.slice(0, idx).trim();
        if (key) out[key] = trimmed.slice(idx + 1).trim();
      }
    }
    return out;
  }
  function envToText(env: Record<string, string> | undefined): string {
    return Object.entries(env ?? {})
      .map(([k, v]) => `${k}=${v}`)
      .join("\n");
  }

  function openAdd() {
    setEditing(null);
    setForm(emptyForm);
    setTools([]);
    setTab("config");
    setOpen(true);
  }

  function openPreset(p: MCPPreset) {
    setEditing(null);
    setForm({
      name: p.name,
      transport: p.transport,
      command: p.command ?? "",
      args: p.args ?? "",
      url: p.url ?? "",
      env: "",
      insecure: false,
    });
    setTools([]);
    setTab("config");
    setOpen(true);
  }

  function openEdit(s: MCPServer) {
    setEditing(s);
    setForm({
      name: s.name,
      transport: s.transport,
      command: s.command ?? "",
      args: (s.args ?? []).join(" "),
      url: s.url ?? "",
      env: envToText(s.env),
      insecure: s.insecure ?? false,
    });
    setTab("config");
    setOpen(true);
    loadTools(s.id);
  }

  async function loadTools(id: number) {
    setToolsLoading(true);
    try {
      setTools(await api.mcpTools(id));
    } catch {
      setTools([]);
    } finally {
      setToolsLoading(false);
    }
  }

  async function saveForm() {
    if (!form.name.trim()) {
      toast.error(ui("screen.fbc79033bfa23d"));
      return;
    }
    if (form.transport === "stdio" && !form.command.trim()) {
      toast.error(ui("screen.6e9a1a549d159a"));
      return;
    }
    if (form.transport !== "stdio" && !form.url.trim()) {
      toast.error(ui("screen.fb19ca44a607a5"));
      return;
    }
    setSaving(true);
    try {
      const base =
        form.transport !== "stdio"
          ? {
              transport: form.transport,
              url: form.url.trim(),
              command: "",
              args: [] as string[],
              env: parseEnv(form.env), // 远程模式下 env 即请求头
              insecure: form.insecure,
            }
          : {
              transport: "stdio" as const,
              command: form.command.trim(),
              args: form.args.trim() ? form.args.trim().split(/\s+/) : [],
              env: parseEnv(form.env),
              insecure: false,
            };
      await api.saveMcpServer({
        ...(editing ? { id: editing.id } : {}),
        name: form.name.trim(),
        enabled: editing ? editing.enabled : true,
        ...base,
      });
      toast.success(editing ? ui("screen.1bd91a7d0c53c9") : ui("screen.53b36687882f85"));
      if (!editing) setOpen(false);
      load();
    } catch (e) {
      toast.error(ui("screen.6ade7baf8737c0") + (e as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function refreshTools() {
    if (!editing) return;
    setRefreshing(true);
    try {
      const t = await api.refreshMcpServer(editing.id);
      setTools(t);
      toast.success(ui("screen.536acc520167f3", { v0: t.length }));
      load();
    } catch (e) {
      toast.error(ui("screen.0c57a1d38e6afa") + (e as Error).message);
    } finally {
      setRefreshing(false);
    }
  }

  async function removeServer(s: MCPServer) {
    try {
      await api.deleteMcpServer(s.id);
      toast.success(ui("screen.e196bc4beeeaad", { v0: s.name }));
      setOpen(false);
      load();
    } catch (e) {
      toast.error(ui("screen.0580fcee37e020") + (e as Error).message);
    }
  }

  async function toggleEnabled(s: MCPServer) {
    try {
      await api.saveMcpServer({ ...s, enabled: !s.enabled });
      load();
    } catch (e) {
      toast.error(ui("screen.37cdfdb143a7a8") + (e as Error).message);
    }
  }

  async function toggleVisibility(serverId: number, agentId: string, agentName: string) {
    const on = (visibility[serverId] ?? []).includes(agentId);
    try {
      await api.toggleVisibility(agentId, "mcp", serverId, !on);
      toast.success(
        ui("screen.3c3fed693f6db5", {
          v0: on ? ui("screen.2cd0f3be8738a8") : ui("screen.2e87bd556c124f"),
          v1: agentName,
        }),
      );
      load();
    } catch (e) {
      toast.error(ui("screen.37cdfdb143a7a8") + (e as Error).message);
    }
  }

  function renderForm() {
    return (
      <div className="grid gap-4 py-4">
        <div className="grid gap-2">
          <Label>{ui("screen.84dada05d8d523")}</Label>
          <div className="flex gap-2">
            <Button
              type="button"
              variant={form.transport === "stdio" ? "default" : "outline"}
              onClick={() => setF({ transport: "stdio" })}
            >
              {ui("screen.45b3199c421835")}
            </Button>
            <Button
              type="button"
              variant={form.transport === "http" ? "default" : "outline"}
              onClick={() => setF({ transport: "http" })}
            >
              {ui("screen.3bdf0ff38a5f12")}
            </Button>
            <Button
              type="button"
              variant={form.transport === "sse" ? "default" : "outline"}
              onClick={() => setF({ transport: "sse" })}
            >
              {ui("screen.f70349dee545aa")}
            </Button>
          </div>
        </div>
        <div className="grid gap-2">
          <Label htmlFor="m-name">{ui("screen.d44e9b3d3b31d3")}</Label>
          <Input
            id="m-name"
            placeholder="filesystem"
            value={form.name}
            onChange={(e) => setF({ name: e.target.value })}
          />
        </div>
        {form.transport === "stdio" ? (
          <>
            <div className="grid gap-2">
              <Label htmlFor="m-cmd">{ui("screen.928f87d4507bf9")}</Label>
              <Input
                id="m-cmd"
                className="font-mono"
                placeholder="npx"
                value={form.command}
                onChange={(e) => setF({ command: e.target.value })}
              />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="m-args">{ui("screen.f99517115abfc7")}</Label>
              <Input
                id="m-args"
                className="font-mono"
                placeholder="-y @modelcontextprotocol/server-filesystem /data"
                value={form.args}
                onChange={(e) => setF({ args: e.target.value })}
              />
            </div>
          </>
        ) : (
          <div className="grid gap-2">
            <Label htmlFor="m-url">{ui("screen.63340f3743eeeb")}</Label>
            <Input
              id="m-url"
              className="font-mono"
              placeholder="https://mcp.example.com/mcp"
              value={form.url}
              onChange={(e) => setF({ url: e.target.value })}
            />
            <label className="flex items-center gap-2 text-sm">
              <Checkbox checked={form.insecure} onCheckedChange={(v) => setF({ insecure: v === true })} />
              {ui("screen.5938afb19912b5")}
            </label>
          </div>
        )}
        <div className="grid gap-2">
          <Label htmlFor="m-env">
            {form.transport !== "stdio" ? ui("screen.1b79247a56f3a5") : ui("screen.4c47bd79cb47ae")}
          </Label>
          <Textarea
            id="m-env"
            className="font-mono"
            placeholder={form.transport !== "stdio" ? "Authorization=Bearer xxxx" : "API_KEY=xxxx\nFOO=bar"}
            value={form.env}
            onChange={(e) => setF({ env: e.target.value })}
          />
        </div>
      </div>
    );
  }

  function renderTools() {
    return (
      <div className="flex flex-col gap-3 py-4">
        <div className="flex items-center justify-between">
          <span className="text-muted-foreground text-sm">
            {tools.length} {ui("screen.e43b2a10830f3e")}
          </span>
          <Button size="sm" variant="outline" disabled={refreshing} onClick={refreshTools}>
            <RefreshCwIcon className={refreshing ? "animate-spin" : ""} /> {ui("screen.aee88743413144")}
          </Button>
        </div>
        {toolsLoading ? (
          <p className="text-muted-foreground text-sm">{ui("screen.4927a53bcc886a")}</p>
        ) : tools.length === 0 ? (
          <p className="text-muted-foreground text-sm">{ui("screen.f8ed21a54f39ec")}</p>
        ) : (
          <div className="flex flex-col divide-y">
            {tools.map((t) => (
              <div key={t.name} className="py-2.5">
                <code className="font-mono text-sm">{t.name}</code>
                {t.description && (
                  <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">{t.description}</p>
                )}
              </div>
            ))}
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">MCP</h1>
        <p className="text-muted-foreground text-sm">{ui("screen.87d38b3a8308a7")}</p>
      </div>

      <div className="flex flex-col gap-2">
        <div className="flex items-baseline gap-2">
          <h2 className="text-sm font-medium">常用 MCP 预设</h2>
          <span className="text-muted-foreground text-xs">
            点击即填充配置，确认后再保存（依赖见每个预设的说明）
          </span>
        </div>
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-4">
          {mcpPresets.map((p) => (
            <button
              key={p.name}
              type="button"
              onClick={() => openPreset(p)}
              className="bg-card hover:border-primary/60 flex flex-col items-start gap-1 rounded-lg border p-3 text-left transition hover:shadow-sm"
            >
              <span className="flex items-center gap-2 text-sm font-medium">
                <ServerIcon className="text-muted-foreground size-4" /> {p.title}
              </span>
              <span className="text-muted-foreground line-clamp-2 text-xs leading-relaxed">
                {p.description}
              </span>
              {p.requires ? (
                <span className="text-muted-foreground/80 text-[11px]">{p.requires}</span>
              ) : null}
            </button>
          ))}
        </div>
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <button
          type="button"
          onClick={openAdd}
          className="text-foreground/70 border-foreground/70 hover:bg-muted/60 hover:shadow-sm flex min-h-[116px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed transition"
        >
          <PlusIcon className="size-6" />
          <span className="text-sm">{ui("screen.c7121fa89693b0")}</span>
        </button>

        {servers.map((s) => (
          <Card
            key={s.id}
            onClick={() => openEdit(s)}
            className="hover:border-primary/60 cursor-pointer gap-3 transition hover:shadow-sm"
          >
            <CardHeader>
              <div className="flex items-center gap-2">
                <ServerIcon className="text-muted-foreground size-4 shrink-0" />
                <CardTitle className="truncate text-base">{s.name}</CardTitle>
                <Badge variant="outline" className="uppercase">
                  {s.transport}
                </Badge>
                <div className="ml-auto flex items-center gap-2" onClick={(e) => e.stopPropagation()}>
                  <Switch
                    checked={s.enabled}
                    onCheckedChange={() => toggleEnabled(s)}
                    aria-label={ui("screen.f4f0ead1116b5b")}
                  />
                  <Button
                    size="icon"
                    variant="outline"
                    aria-label={ui("screen.2f9daa828907b9")}
                    onClick={() => removeServer(s)}
                  >
                    <Trash2Icon className="text-destructive" />
                  </Button>
                </div>
              </div>
            </CardHeader>
            <CardContent className="grid gap-3">
              <p className="text-muted-foreground text-sm">
                {s.tools && s.tools.length > 0
                  ? ui("screen.0092721f98c2ec", { v0: s.tools.length })
                  : ui("screen.46c990b44f62f8")}
              </p>
              <div className="grid gap-2" onClick={(e) => e.stopPropagation()}>
                <span className="text-muted-foreground text-xs">{ui("screen.6d6c9bd4c4498a")}</span>
                <div className="flex flex-wrap gap-x-4 gap-y-2">
                  {agents.map((a) => (
                    <label key={a.key} className="flex items-center gap-2 text-sm">
                      <Checkbox
                        checked={(visibility[s.id] ?? []).includes(a.id)}
                        onCheckedChange={() => toggleVisibility(s.id, a.id, a.name)}
                      />
                      {a.name}
                    </label>
                  ))}
                </div>
              </div>
            </CardContent>
          </Card>
        ))}
      </div>

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{editing ? editing.name : ui("screen.c52661984f930a")}</SheetTitle>
            <SheetDescription>{ui("screen.797024aa7a9b52")}</SheetDescription>
          </SheetHeader>

          {editing ? (
            <Tabs
              value={tab}
              onValueChange={(v) => setTab(v as "config" | "tools")}
              className="flex min-h-0 flex-1 flex-col px-4"
            >
              <TabsList>
                <TabsTrigger value="config">{ui("screen.148d195e21b05d")}</TabsTrigger>
                <TabsTrigger value="tools">
                  {ui("screen.415dd9f106a567")}
                  {tools.length ? `（${tools.length}）` : ""}
                </TabsTrigger>
              </TabsList>
              <TabsContent value="config" className="min-h-0 flex-1 overflow-y-auto">
                {renderForm()}
                <div className="flex gap-2 pt-2 pb-6">
                  <Button onClick={saveForm} disabled={saving}>
                    {ui("screen.a3030bf8f16dc6")}
                  </Button>
                </div>
              </TabsContent>
              <TabsContent value="tools" className="min-h-0 flex-1 overflow-y-auto">
                {renderTools()}
              </TabsContent>
            </Tabs>
          ) : (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4">
              {renderForm()}
              <div className="pt-2 pb-6">
                <Button onClick={saveForm} disabled={saving}>
                  <PlusIcon /> {ui("screen.7a8a11ead50742")}
                </Button>
              </div>
            </div>
          )}
        </SheetContent>
      </Sheet>
    </div>
  );
}
