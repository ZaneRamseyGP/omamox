#pragma once

#include <QByteArray>
#include <QObject>
#include <QSocketNotifier>
#include <QString>
#include <QStringList>
#include <sys/types.h>

namespace omamox {

class PtyProcess : public QObject {
    Q_OBJECT

public:
    explicit PtyProcess(QObject* parent = nullptr);
    ~PtyProcess() override;

    bool start(const QString& program, const QStringList& args, uint16_t cols = 80, uint16_t rows = 24);
    void stop();
    bool isRunning() const { return m_childPid > 0 && m_masterFd >= 0; }

    void write(const QByteArray& data);
    void resize(uint16_t cols, uint16_t rows);

signals:
    void dataReceived(const QByteArray& data);
    void exited(int exitCode);

private:
    void onMasterReadable();
    void onMasterWritable();
    void cleanupProcess();

    int m_masterFd = -1;
    pid_t m_childPid = -1;
    QSocketNotifier* m_notifier = nullptr;
    QSocketNotifier* m_writeNotifier = nullptr;
    QByteArray m_pending;
};

} // namespace omamox
