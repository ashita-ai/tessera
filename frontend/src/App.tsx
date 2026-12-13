import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { Shell } from "@/components/layout/Shell";
import { ToastProvider } from "@/components/shared/Toast";
import { OverviewPage } from "@/pages/OverviewPage";
import { ServicesPage } from "@/pages/ServicesPage";
import { ServiceDetailPage } from "@/pages/ServiceDetailPage";
import { DiscoveryPage } from "@/pages/DiscoveryPage";
import { ChangeSetsPage } from "@/pages/ChangeSetsPage";
import { ChangeSetDetailPage } from "@/pages/ChangeSetDetailPage";
import { DriftPage } from "@/pages/DriftPage";
import { DiffSandboxPage } from "@/pages/DiffSandboxPage";
import { TeamsPage } from "@/pages/TeamsPage";
import { AuditPage } from "@/pages/AuditPage";

export default function App() {
  return (
    <ToastProvider>
      <BrowserRouter>
        <Routes>
          <Route element={<Shell />}>
            <Route path="/" element={<OverviewPage />} />
            <Route path="/services" element={<ServicesPage />} />
            <Route path="/services/:id" element={<ServiceDetailPage />} />
            <Route path="/discovery" element={<DiscoveryPage />} />
            <Route path="/changesets" element={<ChangeSetsPage />} />
            <Route path="/changesets/:id" element={<ChangeSetDetailPage />} />
            <Route path="/drift" element={<DriftPage />} />
            <Route path="/diff" element={<DiffSandboxPage />} />
            <Route path="/teams" element={<TeamsPage />} />
            <Route path="/audit" element={<AuditPage />} />
            <Route path="*" element={<Navigate to="/" replace />} />
          </Route>
        </Routes>
      </BrowserRouter>
    </ToastProvider>
  );
}
