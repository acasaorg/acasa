import { defineConfig } from "@hey-api/openapi-ts";

export default defineConfig({
  input: "../../api/openapi.json",
  output: process.env["CLIENT_OUT"] ?? "../src/api",
});
