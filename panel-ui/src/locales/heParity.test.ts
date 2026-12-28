import en from "./en/common.json";
import he from "./he/common.json";
import { describe, expect, it } from "vitest";

type LocaleValue = string | { [key: string]: LocaleValue };

const prefixes = [
  "customers",
  "impersonation",
  "nav.user.customers",
  "nav.user.customers_desc",
  "maildomainspage",
  "mailaway",
  "userdashboard.reseller_hint",
  "adminuseroverview.reseller.own_packages",
  "malwareRestore",
  "containment",
  "workers",
  "nav.user.workers",
  "backupdelete",
];

function atPath(value: LocaleValue, path: string): LocaleValue | undefined {
  return path.split(".").reduce<LocaleValue | undefined>((current, key) => {
    if (current === undefined || typeof current === "string") return undefined;
    return current[key];
  }, value);
}

function leaves(value: LocaleValue, prefix: string): Array<[string, string]> {
  if (typeof value === "string") return [[prefix, value]];
  return Object.entries(value).flatMap(([key, child]) => leaves(child, `${prefix}.${key}`));
}

function placeholders(value: string): Set<string> {
  return new Set(Array.from(value.matchAll(/{{\s*([^}]+?)\s*}}/g), (match) => match[1]));
}

describe("Hebrew locale parity", () => {
  for (const prefix of prefixes) {
    it(`${prefix} has every English leaf and matching placeholders`, () => {
      const enValue = atPath(en as LocaleValue, prefix);
      const heValue = atPath(he as LocaleValue, prefix);
      expect(enValue, `English prefix ${prefix} exists`).toBeDefined();
      expect(heValue, `Hebrew prefix ${prefix} exists`).toBeDefined();
      if (enValue === undefined || heValue === undefined) return;

      const heLeaves = new Map(leaves(heValue, prefix));
      for (const [key, enText] of leaves(enValue, prefix)) {
        const heText = heLeaves.get(key);
        expect(heText, `Hebrew key ${key} exists and is non-empty`).toEqual(expect.any(String));
        expect(heText?.trim().length, `Hebrew key ${key} is non-empty`).toBeGreaterThan(0);
        expect(placeholders(heText ?? ""), `placeholders for ${key}`).toEqual(placeholders(enText));
      }
    });
  }
});
