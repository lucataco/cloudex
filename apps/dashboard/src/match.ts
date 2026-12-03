// Matches /s/:ref/agents/:id style patterns; the values come decoded.
export function match(pattern: string, path: string): Record<string, string> | null {
  const p = pattern.split("/");
  const s = path.replace(/\/+$/, "").split("/");
  if (p.length !== s.length && !(pattern.endsWith("/*") && s.length >= p.length - 1)) return null;
  const out: Record<string, string> = {};
  for (let i = 0; i < p.length; i++) {
    const want = p[i]!;
    if (want === "*") return out;
    const got = s[i] ?? "";
    if (want.startsWith(":")) {
      if (!got) return null;
      out[want.slice(1)] = decodeURIComponent(got);
    } else if (want !== got) return null;
  }
  return out;
}
