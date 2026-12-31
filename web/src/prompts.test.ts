import { expect, test } from "vitest";
import { loadPrompt } from "./prompts";

test("loading a prompt never loses typed text", () => {
  const saved = [{ id: "1", name: "A", text: "aaa" }, { id: "2", name: "B", text: "bbb" }];
  expect(loadPrompt("", "aaa", saved)).toBe("aaa");
  expect(loadPrompt("aaa", "bbb", saved)).toBe("bbb"); // untouched, so swapped
  expect(loadPrompt("aaa plus mine", "bbb", saved)).toBe("aaa plus mine\n\nbbb");
});
