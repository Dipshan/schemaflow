import { MigrateForm } from "@/components/migrate/migrateForm";
import type { Metadata } from "next";

export const metadata: Metadata = {
  title: "Migrate · SchemaFlow",
  description: "Record a schema change.",
};

export default function MigratePage() {
  return (
    <div className="max-w-4xl mx-auto px-6 py-8">
      <div className="mb-6">
        <h1 className="text-2xl font-semibold tracking-tight">
          Record Migration
        </h1>
        <p className="text-sm text-muted-foreground mt-1">
          Record a rename, add, or drop operation so SchemaFlow can rewrite
          queries.
        </p>
      </div>
      <MigrateForm />
    </div>
  );
}
