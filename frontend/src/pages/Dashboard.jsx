import { useEffect, useState } from "react";
import { FileText } from "lucide-react";
import { apiFetch, errText } from "../api";
import { useAppData } from "../context/AppDataContext";
import { PageHeader, LinkButton, Spinner, Banner } from "../components/ui";
import ReportDoc from "../components/ReportDoc";

export default function Dashboard() {
  const { user } = useAppData();
  const [doc, setDoc] = useState(null);
  const [err, setErr] = useState("");
  const [page, setPage] = useState(1);
  useEffect(() => {
    let live = true; setErr("");
    apiFetch(`/api/dashboard?size=10&page=${page - 1}`).then((d) => live && setDoc(d)).catch((e) => live && setErr(errText(e)));
    return () => { live = false; };
  }, [page]);
  const canReport = (user?.roles || []).some((r) => ["SYSTEM_ADMINISTRATOR", "CENTRAL_STORE_MANAGER"].includes(r));
  return (
    <>
      <PageHeader title="Dashboard" sub={doc ? `${doc.scope?.sites || ""} · Generated ${new Date(doc.generatedAt).toLocaleString()} by ${doc.generatedBy}` : "Loading your view of the stores"}
        actions={canReport && <LinkButton to="/reports" variant="primary" icon={FileText}>Download report</LinkButton>} />
      {err && <Banner kind="err">{err}</Banner>}
      {!doc && !err && <Spinner />}
      <ReportDoc doc={doc} server={{ page, size: 10, setPage }} />
    </>
  );
}
