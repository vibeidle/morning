import { Compass } from "lucide-react";
import { Link } from "@tanstack/react-router";
import { Page, PageHeader } from "@/components/layout/app-layout";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/display";
import { shellText } from "@/locales/workspace";

export default function NotFoundPage() {
  return (
    <Page>
      <PageHeader title={shellText("NotFoundTitle")} />
      <EmptyState
        className="py-24"
        icon={<Compass />}
        title={shellText("NotFoundDescription")}
        action={
          <Button asChild variant="outline">
            <Link to="/">{shellText("NotFoundHome")}</Link>
          </Button>
        }
      />
    </Page>
  );
}
