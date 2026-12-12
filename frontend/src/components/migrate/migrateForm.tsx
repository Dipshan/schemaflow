"use client";

import { useState } from "react";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { useMigrate } from "@/lib/hooks";

export function MigrateForm() {
  const [eventType, setEventType] = useState("rename_column");
  const [tableName, setTableName] = useState("title_basics_250k");
  const [oldName, setOldName] = useState("");
  const [newName, setNewName] = useState("");
  const [appliedBy, setAppliedBy] = useState("deepshan");

  const { call: migrate, loading, data, error } = useMigrate();

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    await migrate({
      event_type: eventType,
      table_name: tableName,
      old_name: oldName,
      new_name: newName,
      applied_by: appliedBy,
    });
  }

  return (
    <Card>
      <CardContent>
        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label className="text-xs uppercase tracking-wide text-muted-foreground">
              Event Type
            </label>
            <select
              value={eventType}
              onChange={(e) => setEventType(e.target.value)}
              className="w-full mt-1 border rounded px-3 py-2 font-mono text-sm bg-background"
            >
              <option value="rename_column">rename_column</option>
              <option value="add_column">add_column</option>
              <option value="drop_column">drop_column</option>
            </select>
          </div>

          <div>
            <label className="text-xs uppercase tracking-wide text-muted-foreground">
              Table Name
            </label>
            <Input
              value={tableName}
              onChange={(e) => setTableName(e.target.value)}
              className="mt-1 font-mono text-sm"
            />
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div>
              <label className="text-xs uppercase tracking-wide text-muted-foreground">
                Old Name
              </label>
              <Input
                value={oldName}
                onChange={(e) => setOldName(e.target.value)}
                className="mt-1 font-mono text-sm"
                placeholder="primary_title"
              />
            </div>
            <div>
              <label className="text-xs uppercase tracking-wide text-muted-foreground">
                New Name
              </label>
              <Input
                value={newName}
                onChange={(e) => setNewName(e.target.value)}
                className="mt-1 font-mono text-sm"
                placeholder="movie_title"
              />
            </div>
          </div>

          <div>
            <label className="text-xs uppercase tracking-wide text-muted-foreground">
              Applied By
            </label>
            <Input
              value={appliedBy}
              onChange={(e) => setAppliedBy(e.target.value)}
              className="mt-1 font-mono text-sm"
            />
          </div>

          <Button type="submit" disabled={loading}>
            {loading ? "Recording..." : "Record Migration"}
          </Button>

          {error && (
            <div className="rounded-md border border-red-300 bg-red-50 p-3 text-sm text-red-700">
              {error}
            </div>
          )}

          {data && (
            <div className="rounded-md border border-green-300 bg-green-50 p-3 text-sm text-green-800">
              {data.status}: {data.message}
            </div>
          )}
        </form>
      </CardContent>
    </Card>
  );
}
