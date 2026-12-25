import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InputSchema } from "@/components/function-input";
import { PluginConfigForm, type ConfigProblem } from "@/components/settings/plugin-config-form";
import { chooseLocale } from "@/locales/locale-state";

globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} } as never;

const connectorSchema: InputSchema = {
  type: "object",
  additionalProperties: false,
  properties: {
    skipCheck: {
      type: "boolean",
      title: "跳过连接预检查",
      description: "仅用于本地开发或服务上线前调试（对应 CONNECTOR_SKIP_CHECK）。",
    },
    morningEndpoint: {
      type: "string",
      title: "Morning 连接地址",
      description: "留空使用默认本机 channel.sock。",
    },
    morningBindKey: {
      type: "string",
      writeOnly: true,
      title: "Morning 绑定密钥",
      description: "HTTP(S) 连接远程 Morning 时的注册密钥。",
    },
    env: {
      type: "object",
      title: "附加环境变量",
      description: "传递给 connector 子进程的其它 CONNECTOR_* 环境变量键值。",
      additionalProperties: { type: "string" },
    },
  },
};

const connectorDefaults = {
  skipCheck: false,
  morningEndpoint: "",
  morningBindKey: "",
  env: {},
};

function Harness({
  initialConfig = connectorDefaults,
  schema = connectorSchema,
  defaults = connectorDefaults,
  onInvalid = () => {},
}: {
  initialConfig?: Record<string, unknown>;
  schema?: InputSchema;
  defaults?: Record<string, unknown>;
  onInvalid?: (path: string, problem?: ConfigProblem) => void;
}) {
  const [value, setValue] = useState<Record<string, unknown>>(initialConfig);
  const [errors, setErrors] = useState<Record<string, ConfigProblem>>({});
  return (
    <>
      <PluginConfigForm
        schema={schema}
        value={value}
        defaults={defaults}
        initialConfig={initialConfig}
        errors={errors}
        disabled={false}
        resetEpoch={0}
        onChange={setValue}
        onInvalid={(path, problem) => {
          setErrors((prev) => {
            const next = { ...prev };
            if (problem) next[path] = problem;
            else delete next[path];
            return next;
          });
          onInvalid(path, problem);
        }}
      />
      <output data-testid="config-json">{JSON.stringify(value)}</output>
    </>
  );
}

describe("PluginConfigForm", () => {
  beforeEach(() => {
    chooseLocale("zh-Hans");
  });

  afterEach(() => {
    cleanup();
  });

  it("renders setting-oriented controls without automation function-input chrome", () => {
    render(<Harness />);
    expect(screen.queryByText(/函数输入/)).toBeNull();
    expect(screen.queryByRole("button", { name: /不设置/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /^设置 / })).toBeNull();

    const toggle = screen.getByRole("switch", { name: "跳过连接预检查" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("已修改")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "将 跳过连接预检查 恢复默认" }));
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(screen.queryByText("已修改")).toBeNull();
  });

  it("supports reveal toggle, saved badge, and one-click clear for writeOnly secrets", () => {
    render(
      <Harness
        initialConfig={{ ...connectorDefaults, morningBindKey: "mk-1****89ab" }}
      />,
    );
    expect(screen.getByText("已保存")).toBeTruthy();
    const secretInput = screen.getByLabelText("Morning 绑定密钥") as HTMLInputElement;
    expect(secretInput.type).toBe("password");
    expect(secretInput.value).toBe("mk-1****89ab");

    const showBtn = screen.getByRole("button", { name: "显示密钥" });
    expect(showBtn.getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(showBtn);
    expect(secretInput.type).toBe("text");
    expect(screen.getByRole("button", { name: "隐藏密钥" }).getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: "清空密钥" }));
    expect(secretInput.value).toBe("");
    expect(screen.queryByText("已保存")).toBeNull();
  });

  it("edits string-map fields as key-value rows and flags duplicate or empty keys", () => {
    const onInvalid = vi.fn();
    render(<Harness onInvalid={onInvalid} />);

    expect(screen.getByText("尚未添加条目")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /添加一项/ }));

    const [keyInput] = screen.getAllByLabelText("键名");
    const [valInput] = screen.getAllByLabelText("值");
    fireEvent.change(keyInput, { target: { value: "CONNECTOR_LOG_LEVEL" } });
    fireEvent.change(valInput, { target: { value: "debug" } });
    expect(JSON.parse(screen.getByTestId("config-json").textContent ?? "{}").env).toEqual({
      CONNECTOR_LOG_LEVEL: "debug",
    });

    fireEvent.click(screen.getByRole("button", { name: /添加一项/ }));
    const keyInputs = screen.getAllByLabelText("键名");
    const valInputs = screen.getAllByLabelText("值");
    fireEvent.change(keyInputs[1], { target: { value: "CONNECTOR_LOG_LEVEL" } });
    fireEvent.change(valInputs[1], { target: { value: "trace" } });
    expect(screen.getByRole("alert").textContent).toContain("存在重复键名");
    expect(onInvalid).toHaveBeenLastCalledWith("/env", "ConfigDuplicateKey");

    const removeButtons = screen.getAllByRole("button", { name: "删除此项" });
    fireEvent.click(removeButtons[1]);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(JSON.parse(screen.getByTestId("config-json").textContent ?? "{}").env).toEqual({
      CONNECTOR_LOG_LEVEL: "debug",
    });
  });
});
