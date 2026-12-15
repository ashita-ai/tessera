import { lazy } from "react";
import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { Shell } from "@/components/layout/Shell";
import { ToastProvider } from "@/components/shared/Toast";
import { OverviewPage } from "@/pages/OverviewPage";
import { ServicesPage } from "@/pages/ServicesPage";
import { ChangeSetsPage } from "@/pages/ChangeSetsPage";
import { DriftPage } from "@/pages/DriftPage";

const ContractsPage = lazy(() => import("@/pages/ContractsPage").then((m) => ({ default: m.ContractsPage })));
const ServiceDetailPage = lazy(() => import("@/pages/ServiceDetailPage").then((m) => ({ default: m.ServiceDetailPage })));
const DiscoveryPage = lazy(() => import("@/pages/DiscoveryPage").then((m) => ({ default: m.DiscoveryPage })));
const TeamsPage = lazy(() => import("@/pages/TeamsPage").then((m) => ({ default: m.TeamsPage })));
const DiffSandboxPage = lazy(() => import("@/pages/DiffSandboxPage").then((m) => ({ default: m.DiffSandboxPage })));
const ChangeSetDetailPage = lazy(() => import("@/pages/ChangeSetDetailPage").then((m) => ({ default: m.ChangeSetDetailPage })));
const AuditPage = lazy(() => import("@/pages/AuditPage").then((m) => ({ default: m.AuditPage })));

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
            <Route path="/contracts" element={<ContractsPage />} />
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
