import type { TextId } from "../../texts/texts";

const categoryMap: Record<string, TextId> = {
  ai: "storeCategoryAi",
  media: "storeCategoryMedia",
  files: "storeCategoryFiles",
  network: "storeCategoryNetwork",
  passwords: "storeCategoryPasswords",
  monitoring: "storeCategoryMonitoring",
  photos: "storeCategoryPhotos",
  documents: "storeCategoryDocuments",
  home: "storeCategoryHome",
  tools: "storeCategoryTools",
};

export function categoryTextId(category: string): TextId {
  return categoryMap[category.toLowerCase()] ?? "storeCategoryTools";
}

/** Builds a safe GitHub release URL from a repo URL and release tag. */
export function releaseUrl(sourceUrl?: string, tag?: string): string | undefined {
  if (!sourceUrl || !tag) return undefined;
  const base = sourceUrl.trim().replace(/\/+$/, "");
  if (!base.startsWith("https://")) return undefined;
  return `${base}/releases/tag/${encodeURIComponent(tag)}`;
}
