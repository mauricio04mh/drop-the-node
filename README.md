# drop-the-node

> Go ahead, drop a node: the beat goes on.

Servicio de streaming multimedia tolerante a fallos. Si un nodo de almacenamiento se cae mientras alguien escucha, la reproducción continúa desde otra copia del contenido.

Proyecto final de **Sistemas Distribuidos 2026**, Facultad de Matemática y Computación, Universidad de La Habana.

## Equipo

| Integrante | Grupo |
|---|---|
| Mauricio Medina Hernández | C412 |
| Guillermo Hughes Cardona | C411 |

## Documentación

- Arquitectura: los procesos y cómo se comunican, en el [prototipo](docs/architecture.md) y en la [versión nativa](docs/architecture-native.md).
- [Contrato](docs/contract.md): lo que el sistema promete a quien lo usa.
- [Decisiones de diseño](docs/decisions.md): cada problema, las soluciones valoradas y la elegida.
- [Principios](docs/principles.md): las reglas que guían el diseño.
- [Dependencias del middleware](docs/middleware.md): qué pide el sistema a Ray y qué no.
- Informe de la versión nativa: [servicio y arquitectura](docs/informe/1-servicio-y-arquitectura.md), [una operación y dos fallos](docs/informe/2-operacion-y-fallos.md) y [garantías](docs/informe/anexo-garantias.md).
- Experimentos del prototipo: [E1, caída de una fuente](docs/experiments/E1-caida-de-una-fuente.md) y [E2, varios clientes](docs/experiments/E2-varios-clientes.md).
- Experimentos de la versión nativa: [E3, pares de fallos](docs/experiments/E3-pares-de-fallos.md), [E4, carga y conflictos](docs/experiments/E4-carga-y-conflictos.md), [E5, ajuste de plazos](docs/experiments/E5-ajuste-de-plazos.md) y [E6, trazas](docs/experiments/E6-trazas.md).
- [Panel web](docs/panel.md): cómo usarlo y un recorrido para provocar cada fallo.
- Instalación, uso y pruebas del [prototipo](prototype/README.md) y de la [versión nativa](native/README.md).
- [Uso de inteligencia artificial](AI_USE.md).

## Tema: P10 · Servicio de transmisión multimedia tolerante a fallos

Texto del catálogo oficial de proyectos de la asignatura:

> **Descripción**
>
> El proyecto combina búsqueda de metadatos y entrega continua de datos. La caída de una fuente de almacenamiento durante la reproducción debe convertirse en un caso observable que el sistema pueda superar mediante almacenamiento en búfer, replicación, selección de fuentes y conmutación por fallo.
>
> **Objetivo general**
>
> Construir un servicio que permita subir contenido multimedia debidamente autorizado, buscar y listar metadatos y reproducir desde almacenamiento distribuido. Los mecanismos internos de entrega, almacenamiento en búfer, ubicación y recuperación ante fallos son decisiones de diseño.

*Fuente: Sistemas Distribuidos 2026 · Catálogo de proyectos, P10.*
