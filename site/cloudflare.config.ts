import { defineConfig } from "cf/config";

export default defineConfig({
  worker: {
    name: "pintu-computer",
    compatibilityDate: "2026-12-01",
    domains: ["pintu.computer"],
    workersDev: false,
    assets: { notFoundHandling: "404-page" },
  },
});
