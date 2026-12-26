#pragma once

#include <QList>
#include <QString>
#include <QVariantList>
#include <QVariantMap>

namespace omamox {

struct HostConfig {
    QString id;
    QString name;
    bool isLocal = false;
    QString url;            // Remote HTTPS/HTTP URL (empty for auto-discovered local host)
    QString token;          // Optional Bearer token
    bool useTailscaleSsh = false;

    QVariantMap toVariantMap() const;
};

class HostStore {
public:
    explicit HostStore(const QString& configPath = QString());

    static QString defaultConfigPath();
    static QString discoverLocalSocketPath();
    static QString discoverLocalApiToken();
    static QString defaultLocalTcpUrl();

    bool load();
    bool save() const;

    const QList<HostConfig>& hosts() const { return m_hosts; }
    QVariantList hostsVariant() const;

    QString activeHostId() const { return m_activeHostId; }
    HostConfig activeHost() const;
    bool selectHost(const QString& id);

    HostConfig addRemoteHost(const QString& name, const QString& url, const QString& token, bool useTailscaleSsh);
    bool updateHost(const QString& id, const QString& name, const QString& url, const QString& token, bool useTailscaleSsh);
    bool removeHost(const QString& id);

    QString configPath() const { return m_configPath; }
    bool isCorrupt() const { return m_corrupt; }
    QString lastError() const { return m_lastError; }

private:
    void ensureLocalHost();

    QString m_configPath;
    QString m_activeHostId;
    QList<HostConfig> m_hosts;
    bool m_corrupt = false;
    mutable QString m_lastError;
};

} // namespace omamox
