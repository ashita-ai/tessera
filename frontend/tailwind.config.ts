import type { Config } from "tailwindcss";

// Tailwind needs an alpha placeholder for utilities such as border-accent/30.
const color = (name: string) => `rgb(var(--${name}-rgb) / <alpha-value>)`;

export default {
  content: ["./index.html", "./src/**/*.{ts,tsx}"],
  theme: {
    extend: {
      colors: {
        bg: { DEFAULT: color("bg"), raised: color("bg-raised"), surface: color("bg-surface"), hover: color("bg-hover") },
        accent: { DEFAULT: color("accent"), dim: "var(--accent-dim)", mid: "var(--accent-mid)" },
        red: { DEFAULT: color("red"), dim: "var(--red-dim)" },
        amber: { DEFAULT: color("amber"), dim: "var(--amber-dim)" },
        green: color("green"),
        t1: color("text-1"),
        t2: color("text-2"),
        t3: color("text-3"),
        line: { DEFAULT: color("line"), strong: color("line-strong") },
      },
      fontFamily: {
        sans: ["ui-sans-serif", "system-ui", "sans-serif"],
        mono: ["ui-monospace", "SFMono-Regular", "Menlo", "Consolas", "monospace"],
      },
      fontSize: {
        "2xs": ["0.6875rem", { lineHeight: "1rem" }],
        xs: ["0.8125rem", { lineHeight: "1.125rem" }],
        lg: ["1.25rem", { lineHeight: "1.75rem" }],
      },
    },
  },
  plugins: [],
} satisfies Config;
